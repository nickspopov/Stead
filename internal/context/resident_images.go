package context

import (
	"context"
	"fmt"
	"slices"
)

// Media lives shorter in a Resident's request than text. The newest images
// and audio are sent; older ones give way to a label that names the message,
// whose original stays in history. Folds, the recent window and preparation
// measure text only: old media never push text out. The configured budget is a
// soft target for the whole request. Media that must be sent may exceed it; the
// rest get what the selected text leaves of it, but at least 1/optionalShare of
// the budget, so near the target a request can end a little above it. Nothing
// exceeds the model's limit.

// ErrMedia reports that the media a Resident request must carry exceed what one
// request can: those not yet answered, of the current request and of the latest
// tool result.
var ErrMedia = fmt.Errorf("the images and audio of the current request and the latest tool result do not fit one request together: %w", ErrBudget)

// mediaLoad is an amount of media: images, decoded bytes and estimated tokens.
type mediaLoad struct{ images, bytes, tokens int }

func (a mediaLoad) within(b mediaLoad) bool {
	return a.images <= b.images && a.bytes <= b.bytes && a.tokens <= b.tokens
}

// Hiding a row changes the request from there on, and a provider may find the
// unchanged part cached only a short way back: Anthropic searches 20 content
// blocks behind its one breakpoint, for an earlier request that ended there and
// was the same so far. So when a result brings new tool media, those of the
// results before it leave together, once the oldest is more than nearBlocks
// back and while it is within reachBlocks. What was sent when others left, or
// fell further behind, stays until the class exceeds its window; one costly
// change then removes all but the newest.
const (
	nearBlocks  = 12
	reachBlocks = 18
)

// toolWindow and attachmentWindow bound the media of each class. Attachments,
// which people sent, have more room and leave by size alone, down to half, so
// that this rarely happens. limit is the model's input limit in tokens.
func toolWindow(limit int) mediaLoad       { return mediaLoad{20, 4 << 20, limit / 8} }
func attachmentWindow(limit int) mediaLoad { return mediaLoad{20, 8 << 20, limit / 4} }

func (r sourceMetric) hasMedia() bool { return r.decoded > 0 }

// mediaView returns the accepted media choice continued to the end of history,
// to be completed with recent once the recent window is known, and the rows
// whose media the last accepted request sent: all with media when a release
// without a media window made it.
func (m *Manager) mediaView(ctx context.Context, id string, x *residentIndex, last Manifest) (*mediaView, map[int]bool, error) {
	var s mediaState
	if err := m.get(ctx, mediaKey(id), &s); err != nil {
		return nil, nil, err
	}
	ids := last.HistoryIDs
	if len(ids) > 0 && s.Through == ids[len(ids)-1] {
		ids = s.Live
	}
	sent := map[int]bool{}
	for _, row := range ids {
		if i := x.position(row); i < len(x.rows) && x.rows[i].id == row && x.rows[i].hasMedia() {
			sent[i] = true
		}
	}
	return x.view(s), sent, nil
}

// place counts r's content blocks after the rows before it: one for the row,
// one for each image a person attached, one for a response's reasoning.
func (x *residentIndex) place(r *sourceMetric) {
	var last sourceMetric
	if len(x.rows) > 0 {
		last = x.rows[len(x.rows)-1]
	}
	r.block, r.cut = last.block+1, last.cut
	switch {
	case r.input:
		r.block += r.images
	case !r.tool && (last.tool || last.input):
		r.block++
		r.cut = last.block
	}
}

// mediaState records, with an accepted layout, which media its request sent.
// It has a key of its own: a release without a media window ignores it, and a
// missing or older record is brought up to date from history.
type mediaState struct {
	// Through is the last message of the request, Live the messages whose media
	// it sent, Settled its content blocks when media last left.
	Through int64   `json:"through"`
	Live    []int64 `json:"live"`
	Settled int     `json:"settled"`
}

// mediaView is the choice of media for one build. Media that left stay out,
// except the latest tool result's when the recent window grows back over it.
type mediaView struct {
	x *residentIndex
	// live are the rows whose media are sent. request and answered are the
	// newest request and the newest assistant row, newest the cut of the last
	// response whose results have media; -1 for none.
	live                      []int
	request, answered, newest int
	// tail is the first row of the recent window, which is always verbatim.
	tail int
	// settled counts the content blocks when media last left: a request sent
	// before then is no longer a prefix of the next.
	settled int
}

func mediaKey(id string) string { return "context:media:" + id }

// view continues the accepted choice s over the rows after it.
func (x *residentIndex) view(s mediaState) *mediaView {
	v := &mediaView{x: x, request: -1, answered: -1, newest: -1}
	from := 0
	if at := x.position(s.Through); at < len(x.rows) && x.rows[at].id == s.Through {
		from, v.settled = at+1, s.Settled
		for _, id := range s.Live {
			if i := x.position(id); i <= at && x.rows[i].id == id && x.rows[i].hasMedia() {
				v.live = append(v.live, i)
			}
		}
	}
	for i, r := range x.rows {
		switch {
		case r.request:
			v.request = i
		case !r.input && !r.tool:
			v.answered = i
		}
		if r.tool && r.hasMedia() {
			v.newest = r.cut
		}
		if i < from {
			continue
		}
		if r.hasMedia() {
			v.live = append(v.live, i)
			if r.tool {
				v.batch(r.block)
			}
		}
		// An answer or a new request can end what had to be sent.
		if r.hasMedia() || r.request || i == v.answered {
			v.bound(r.block)
		}
	}
	return v
}

// end is the number of content blocks of the whole history.
func (v *mediaView) end() int {
	if n := len(v.x.rows); n > 0 {
		return v.x.rows[n-1].block
	}
	return 0
}

func (v *mediaView) state() mediaState {
	s := mediaState{Live: make([]int64, len(v.live)), Settled: v.settled}
	if n := len(v.x.rows); n > 0 {
		s.Through = v.x.rows[n-1].id
	}
	for n, i := range v.live {
		s.Live[n] = v.x.rows[i].id
	}
	return s
}

// required reports media that must be sent: those of the newest request, all
// that no response followed, and those of the latest response whose results have
// any while it is in the recent window. Past that window an answered result is
// optional and folds with its exchange, so it reserves no room.
func (v *mediaView) required(i int) bool {
	r := v.x.rows[i]
	return i == v.request || i > v.answered || r.tool && r.cut == v.newest && i >= v.tail
}

func (v *mediaView) load(of func(int) bool) mediaLoad {
	var sum mediaLoad
	for _, i := range v.live {
		if of(i) {
			r := v.x.rows[i]
			sum.images += r.images
			sum.bytes += r.decoded
			sum.tokens += r.media
		}
	}
	return sum
}

func (v *mediaView) any(int) bool        { return true }
func (v *mediaView) tool(i int) bool     { return v.x.rows[i].tool }
func (v *mediaView) attached(i int) bool { return !v.x.rows[i].tool }
func (v *mediaView) optional(i int) bool { return !v.required(i) }

// hide ends sending the media of the rows that leave, oldest first. end is the
// number of content blocks of the request they leave.
func (v *mediaView) hide(end int, leaves func(int) bool) {
	kept := make([]int, 0, len(v.live))
	all := v.live
	for n, i := range all {
		v.live = append(kept[:len(kept):len(kept)], all[n:]...)
		if leaves(i) {
			v.settled = end
		} else {
			kept = append(kept, i)
		}
	}
	v.live = kept
}

// cheap selects the older tool media whose removal leaves an earlier request
// that is still a prefix within the provider's reach.
func (v *mediaView) cheap(end int) func(int) bool {
	settled := v.settled
	return func(i int) bool {
		r := v.x.rows[i]
		return r.tool && !v.required(i) && r.cut >= settled && end-r.cut <= reachBlocks
	}
}

func (v *mediaView) oldTool(i int) bool { return v.tool(i) && v.optional(i) }

// batch lets older tool media leave together when a result brought new ones.
func (v *mediaView) batch(end int) {
	cheap := v.cheap(end)
	for _, i := range v.live {
		if cheap(i) && end-v.x.rows[i].cut > nearBlocks {
			v.hide(end, cheap)
			return
		}
	}
}

// bound keeps each class within its window and the whole within what a request
// can carry. There the oldest leave first, and media not answered yet only once
// a later input replaced the conflict: until then it is ErrMedia. Their label
// then tells the model that it has not seen them.
func (v *mediaView) bound(end int) {
	for _, leaves := range []func(int) bool{v.cheap(end), v.oldTool} {
		if !v.load(v.tool).within(toolWindow(v.x.limit)) {
			v.hide(end, leaves)
		}
	}
	if window := attachmentWindow(v.x.limit); !v.load(v.attached).within(window) {
		half := mediaLoad{window.images / 2, window.bytes / 2, window.tokens / 2}
		v.hide(end, func(i int) bool { return v.attached(i) && v.optional(i) && !v.load(v.attached).within(half) })
	}
	if v.over() {
		v.hide(end, v.oldTool)
		v.hide(end, func(i int) bool { return v.optional(i) && v.over() })
	}
}

// recent completes the choice for the recent window that starts at row tail.
func (v *mediaView) recent(tail int) {
	v.tail = tail
	v.restore()
	v.bound(v.end())
	v.settle()
}

// restore sends the latest tool result again when it left as optional and must
// be sent now. One that left because the required media did not fit together
// stays out while they still do not.
func (v *mediaView) restore() {
	live := map[int]bool{}
	for _, i := range v.live {
		live[i] = true
	}
	var missing []int
	bytes := v.load(v.required).bytes
	for i, r := range v.x.rows {
		if r.tool && r.hasMedia() && r.cut == v.newest && v.required(i) && !live[i] {
			missing = append(missing, i)
			bytes += r.decoded
		}
	}
	if len(missing) == 0 || bytes > MaxImageBytes {
		return
	}
	v.live = append(v.live, missing...)
	slices.Sort(v.live)
	v.settled = v.end()
}

func (v *mediaView) over() bool { return v.load(v.any).bytes > MaxImageBytes }

// settle resolves an excess of required media that a later input ended: the
// newest request keeps its own, then the newest others stay.
func (v *mediaView) settle() {
	shown := -1
	for _, i := range v.live {
		if v.tool(i) {
			shown = i
		}
	}
	later := false
	for i := shown + 1; i < len(v.x.rows); i++ {
		later = later || v.x.rows[i].input
	}
	if later {
		v.hide(v.end(), func(i int) bool { return i != v.request && v.over() })
	}
}

// fit drops optional media beyond room, then until the request's safe price is
// within limit. raw tells the rows shown as they are. Media that cost no more
// than their label stay: leaving them out saves nothing.
func (v *mediaView) fit(raw func(int) bool, room, limit int, price func(*mediaView) int) {
	end := v.end()
	v.hide(end, func(i int) bool { return !raw(i) })
	over := func(room int) bool { return v.load(v.optional).tokens > room }
	worth := func(i int) bool { return v.optional(i) && v.x.rows[i].media > textTokens(v.x.rows[i].label+2) }
	for _, leaves := range []func(int) bool{v.cheap(end), v.tool} {
		if over(room) {
			v.hide(end, func(i int) bool { return worth(i) && leaves(i) })
		}
	}
	if over(room) {
		v.hide(end, func(i int) bool { return worth(i) && over(room/2) })
	}
	saves := func(i int) bool {
		without := *v
		without.live = slices.DeleteFunc(slices.Clone(v.live), func(j int) bool { return j == i })
		return price(&without) < price(v)
	}
	for _, leaves := range []func(int) bool{v.cheap(end), v.tool, v.any} {
		if price(v) > limit {
			v.hide(end, func(i int) bool { return v.optional(i) && leaves(i) && saves(i) })
		}
	}
}

// optionalShare is the part of the budget optional media may always use: with
// no allowance the request would change behind its last cached prefix in every
// step, and all of it would be written again.
const optionalShare = 32

// mediaLabel stands in for the media of a row that a request leaves out.
func mediaLabel(r sourceMetric) string {
	label := ""
	if r.images > 0 {
		what := "image(s)"
		if r.video {
			what = "video frame(s)"
		}
		label = fmt.Sprintf("\n[host media] %d %s of [m%d] not in this request. Do not describe any you have not seen; stead.recall.image(%d, index) shows one.", r.images, what, r.id, r.id)
	}
	if r.audio {
		label += fmt.Sprintf("\n[host media] The audio of [m%d] is not in this request; recall cannot play it.", r.id)
		if !r.video {
			label += " To hear it again, pass the path from that call to stead.audio.attach; if the file is gone, say so."
		}
	}
	if r.video {
		label += " stead.video.view with this result's source_ref shows and plays that window again without another upload."
	}
	return label
}
