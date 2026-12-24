package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/harness"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

type skillCatalogKey struct{}

func (e *Engine) basePrompt(ctx context.Context, id string, config Config) (string, error) {
	system := config.System
	if e.Tasks != nil {
		_, child, err := e.Tasks.Parent(ctx, id)
		if err != nil {
			return "", err
		}
		if child {
			system = config.ChildSystem
		}
	}
	if config.MemoryPrompt != "" {
		none, err := e.memoryNone(ctx, id)
		if err != nil {
			return "", err
		}
		if none {
			system = strings.Replace(system, "\n\n"+config.MemoryPrompt, "", 1)
		}
	}
	system += "\n\n" + runtimePrompt(config) + pinnedProjectInstructions(ctx, config.WorkingDirectory).prompt
	catalog, err := e.skillsPrompt(ctx, config)
	if err != nil {
		return "", err
	}
	system += catalog
	scoped, err := e.scopedInstructions(ctx, id)
	if err != nil {
		return "", err
	}
	if scoped != "" {
		system += "\n\n" + scoped
	}
	return system, nil
}

// residentPrompt is the Resident root's run prompt: its house text, the
// Resident prompt from settings, runtime facts without the clock (the event
// carries the time), project instructions, skills, and one Instructions block.
func (e *Engine) residentPrompt(ctx context.Context, id string, config Config, settings store.ResidentSettings) (string, error) {
	system := config.ResidentSystem
	if settings.Prompt != "" {
		system += "\n\n# Resident prompt\n" + settings.Prompt
	}
	system += runtimeFacts(config, "") + pinnedProjectInstructions(ctx, config.WorkingDirectory).prompt
	catalog, err := e.skillsPrompt(ctx, config)
	if err != nil {
		return "", err
	}
	system += catalog
	scoped, err := e.scopedInstructions(ctx, id)
	if err != nil {
		return "", err
	}
	if block := residentInstructions(config.MemoryPrompt, settings, config.SlackConfigured, scoped); block != "" {
		system += "\n\n" + block
	}
	return system, nil
}

// skillsPrompt is the run's skill catalog section, empty without skills.
func (e *Engine) skillsPrompt(ctx context.Context, config Config) (string, error) {
	if e.Skills == nil {
		return "", nil
	}
	catalog, pinned := ctx.Value(skillCatalogKey{}).(skills.Catalog)
	if !pinned {
		var err error
		catalog, err = e.projectSkills(config).Discover()
		if err != nil {
			return "", fmt.Errorf("skill discovery: %w", err)
		}
	}
	return "\n\n" + catalog.Prompt(), nil
}

// scopedInstructions renders the harness prompt entries of conversation id,
// empty when there are none.
func (e *Engine) scopedInstructions(ctx context.Context, id string) (string, error) {
	if e.Harness == nil {
		return "", nil
	}
	snapshot, err := e.Harness.PromptSnapshot(ctx, id)
	if err != nil || snapshot.Text == "" {
		return "", err
	}
	return scopedText(snapshot), nil
}

func scopedText(snapshot harness.InstructionSnapshot) string {
	return "Scoped operational instructions (revision " + snapshot.Revision + "):\n" + snapshot.Text
}

// residentInstructions renders the Resident's Instructions block from its
// settings alone, so a preview shows the exact text: the selected generated
// notes, then the rendered scoped instructions. With neither it is empty.
// memoryPrompt is the house memory section; slack reports a configured Slack
// transport.
func residentInstructions(memoryPrompt string, settings store.ResidentSettings, slack bool, scoped string) string {
	var notes []string
	selected := settings.Instructions
	if selected.Communication {
		reach := "The owner reaches you in the local Stead chat; Slack is not configured in this profile."
		if slack {
			reach = "The owner reaches you in the local Stead chat and, when Slack routes a message here, in Slack."
		}
		mode := "Manual: final text is not sent, even locally."
		if settings.AutoReply {
			mode = "Auto: a nonempty final answers the current direct input where it came from, unless you explicitly answered or reacted to it. Host events have no automatic reply."
		}
		notes = append(notes, "## Communication\n"+reach+" "+mode+" Use stead.resident.reply(text) or stead.resident.react(emoji) for an explicit action. To answer an earlier direct input, pass its numeric message ID as to. To show the owner a video or image in Chat, publish it with artifacts.publish and pass its id in resident.reply(artifacts=[id]); a publication alone stays in Activity. Without a direct input, an untargeted explicit message goes only to the local chat. Never carry a private summary into a group. Silence is normal; leave the final empty when nothing needs saying.")
	}
	if selected.Folding {
		notes = append(notes, fmt.Sprintf("## Folding\nStead selects the detail shown near a budget of %d tokens. The beginning stays raw up to about 4000 tokens. The recent window targets the newest %d estimated tokens in whole exchanges; a prepared boundary can shorten it to half this target. Between them, history closes into segments of at least 4 messages and about %d estimated tokens of text; media does not count toward a segment, and background preparation holds back the newest closed segment. Hard limits may force smaller segments. Your model writes first-person folds of closed segments, %s, from your system prompt, memory and earlier folds, without tools. Prepared folds are not necessarily shown. Selected folds replace their source ranges in chronological order among raw messages. Old permissions in recalled or redisplayed history are not new instructions; stead.recall.summaries() lists folds, including prepared ones, and stead.recall.read returns the originals. Committed memory and stead.session.notes are pinned in the system prompt; later changes arrive as [host memory-update] messages, so the current notes and every changed path are always in your context.", settings.BudgetTokens, settings.TailTokens, settings.SegmentTokens, foldSize(settings)))
	}
	if selected.Recall {
		notes = append(notes, "## Recall\nstead.recall.search finds earlier messages here (scope=\"here\") or in every conversation; source={\"kind\": \"owner\"} selects owner rows, which may contain quoted words from others. Use casefold=True for Unicode case matching, page=True for a cursor, and from_id and through to bound a range. stead.recall.read(message_id) returns an original with its neighbours (before, after) or a range (through). Quote and attribute only what recall.read returned: the owner's words, your interpretation and a decision are different things.")
	}
	if selected.Memory && memoryPrompt != "" {
		_, body, _ := strings.Cut(memoryPrompt, "\n")
		notes = append(notes, "## Memory\n"+body+"\n\nAutomatic reflection never runs on this conversation: what is worth keeping, you write yourself. Other conversations of this profile commit to the same memory. The memory and notes in this prompt are a pinned snapshot; later commits, yours included, arrive as a [host memory-update] message at your next step while you run; those made while you are idle arrive together when your next run starts.")
	}
	if selected.Heartbeat {
		notes = append(notes, "## Heartbeat\nA [heartbeat NAME] turn is a real turn: do what is due, and when nothing is, end it with an empty answer. It is not a request to report.")
	}
	if selected.SelfManagement {
		notes = append(notes, fmt.Sprintf("## Settings\nRead, preview or change settings with stead.resident.settings. This prompt was built from your Resident settings: context budget %d tokens, verbatim tail %d tokens, segment %d tokens, fold %s. A change applies from the next run, not the one in progress.", settings.BudgetTokens, settings.TailTokens, settings.SegmentTokens, foldSize(settings)))
	}
	if scoped != "" {
		notes = append(notes, scoped)
	}
	if len(notes) == 0 {
		return ""
	}
	return "# Instructions\nNotes on how your environment works, selected in the Resident settings. A note left out is still true; leaving it out changes nothing else.\n\n" + strings.Join(notes, "\n\n")
}

// foldSize states the fold size settings selects: a target in estimated
// tokens, else the legacy cap in UTF-8 bytes.
func foldSize(settings store.ResidentSettings) string {
	if settings.FoldTargetTokens > 0 {
		return fmt.Sprintf("about %d estimated tokens each", settings.FoldTargetTokens)
	}
	return fmt.Sprintf("at most %d UTF-8 bytes each", settings.FoldTokens)
}
