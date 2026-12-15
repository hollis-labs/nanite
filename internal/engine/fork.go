package engine

import (
	"context"
	"errors"
)

// Fork holds the same exclusion as Verify over both validation and copying.
func (e *Engine) Fork(ctx context.Context, source, through string) (string, error) {
	if through == "" {
		return "", errors.New("nanite: Fork needs a completed turn ID")
	}
	info, err := e.cfg.Store.Conversation(ctx, source)
	if err != nil {
		return "", err
	}
	if info.ParentID != "" || info.Role != "chat" {
		return "", errors.New("nanite: only a root chat can be forked")
	}
	if err := e.claimCheck(source); err != nil {
		return "", err
	}
	report, err := e.validate(ctx, source)
	defer func() {
		e.releaseCheck(source)
		if checkRan(err) {
			e.ObserveIntegrity(ctx, source, "fork", report)
		}
	}()
	if err != nil {
		return "", err
	}
	return e.cfg.Store.Fork(ctx, source, through)
}
