package localclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

// Subscription states. Every StateConnected (the first and each one after a
// loss) and every localapi.EventResync means: refetch the snapshot. Input is
// never resubmitted by the client.
const (
	StateConnected    = "connected"
	StateReconnecting = "reconnecting"
)

// Update is either an event or a connection state change.
type Update struct {
	Event *localapi.Event
	State string
	Err   error
}

const (
	minBackoff    = 250 * time.Millisecond
	maxBackoff    = 5 * time.Second
	maxFrameBytes = 1 << 20
)

// Subscribe streams events for conv ("" = all conversations) and reconnects
// until ctx ends; then the channel closes. The consumer should read promptly:
// a stalled reader makes the daemon drop the stream, which arrives as resync.
func (c *Client) Subscribe(ctx context.Context, conv string) <-chan Update {
	updates := make(chan Update, 64)
	go func() {
		defer close(updates)
		backoff := minBackoff
		for {
			connected, err := c.stream(ctx, conv, updates)
			if ctx.Err() != nil {
				return
			}
			if connected {
				backoff = minBackoff
			}
			if err == nil {
				err = errors.New("event stream closed")
			}
			if !send(ctx, updates, Update{State: StateReconnecting, Err: err}) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, maxBackoff)
		}
	}()
	return updates
}

func send(ctx context.Context, updates chan<- Update, update Update) bool {
	select {
	case updates <- update:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *Client) stream(ctx context.Context, conv string, updates chan<- Update) (connected bool, err error) {
	target := "http://stead/v1/events"
	if q := values("conversation_id", conv); len(q) > 0 {
		target += "?" + q.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, err
	}
	request.Header.Set("Accept", "text/event-stream")
	response, err := c.http.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("event stream: HTTP %d", response.StatusCode)
	}
	if !send(ctx, updates, Update{State: StateConnected}) {
		return true, ctx.Err()
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 64<<10), maxFrameBytes)
	var data []byte
	for scanner.Scan() {
		line := scanner.Bytes()
		switch {
		case len(line) == 0:
			if len(data) == 0 {
				continue
			}
			var event localapi.Event
			if err = json.Unmarshal(data, &event); err != nil {
				return true, fmt.Errorf("event stream: %w", err)
			}
			data = data[:0]
			if !send(ctx, updates, Update{Event: &event}) {
				return true, ctx.Err()
			}
		case bytes.HasPrefix(line, []byte("data:")):
			data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))...)
		}
	}
	return true, scanner.Err()
}
