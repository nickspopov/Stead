package engine

import (
	"context"

	"github.com/nickspopov/stead/internal/tasks"
)

// Delivered message headers.
const taskFromParentLabel = "[task from parent]"

func labelled(header, body string) string {
	return header + "\n\n" + body
}

// senderName is the label-safe name of a sender: a subagent's name or a root
// session's name.
func (e *Engine) senderName(ctx context.Context, sender tasks.Agent) (string, error) {
	name := sender.Name
	if sender.ParentID == "" {
		session, _, err := e.RootSessionConfig(ctx, sender.ID)
		if err != nil {
			return "", err
		}
		name = session.Name
	}
	return tasks.LabelName(name), nil
}

// SenderName implements tasks.SenderNamer, so admitted agent work records the
// same sender name as its label.
func (e *Engine) SenderName(ctx context.Context, id string) (string, error) {
	sender := tasks.Agent{ID: id} // without a task service every conversation is a root session
	if e.Tasks != nil {
		var err error
		if sender, err = e.Tasks.Observe(ctx, id, id); err != nil {
			return "", err
		}
	}
	return e.senderName(ctx, sender)
}

func (e *Engine) agentMessage(ctx context.Context, senderID, recipientID, text string) (string, error) {
	sender, err := e.Tasks.Observe(ctx, senderID, senderID)
	if err != nil {
		return "", err
	}
	recipient, err := e.Tasks.Observe(ctx, senderID, recipientID)
	if err != nil {
		return "", err
	}
	name, err := e.senderName(ctx, sender)
	if err != nil {
		return "", err
	}
	return labelled("[agent-message from "+tasks.Relationship(sender, recipient)+":"+name+"]", text), nil
}

// broadcast labels each copy with the sender's relation to that recipient.
func (e *Engine) broadcast(ctx context.Context, senderID, key, text, mode string) ([]tasks.BroadcastReceipt, error) {
	sender, err := e.Tasks.Observe(ctx, senderID, senderID)
	if err != nil {
		return nil, err
	}
	name, err := e.senderName(ctx, sender)
	if err != nil {
		return nil, err
	}
	return e.Tasks.Broadcast(ctx, senderID, key, text, mode, func(recipient tasks.Agent) string {
		return labelled("[broadcast from "+tasks.Relationship(sender, recipient)+":"+name+"]", text)
	})
}
