package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

func (s *Server) controlNative(ctx context.Context, w storage.Work) (string, outcome) {
	e := w.Command
	fail := func(code, msg string) (string, outcome) { return "", outcome{err: protocol.Err(code, msg)} }
	var body struct {
		Request string `json:"request_id"`
	}
	if e.RoutingKey != "" || decodeJSONNumbers(e.Payload, &body) != nil || body.Request == "" || body.Request == e.RequestID || !time.Now().Before(*e.Deadline) {
		return fail("INVALID_REQUEST", "expected an unexpired control command for a different request")
	}
	token := os.Getenv(s.cfg.Core.Peers[e.From].ConsumerTokenEnv)
	if token == "" || secretDigest(token) != w.Principal {
		return fail("FORBIDDEN", "source authorization changed")
	}
	original := e
	original.RequestID = body.Request
	key := storage.RequestKey(original, w.Principal)
	reply := s.requestState(ctx, key, body.Request, e.Type == "oi.cancel")
	if reply.err == nil {
		store := s.native.store
		if receipt, err := store.LocalResponse(ctx, key); err == nil {
			if receipt.Route() != original.Route().Reverse() || receipt.RequestID != body.Request {
				return fail("FORBIDDEN", "request binding changed")
			}
			tx, err := store.DB.BeginTx(ctx, nil)
			if err != nil {
				return fail("UNAVAILABLE", "cannot replay receipt")
			}
			defer tx.Rollback()
			if store.Enqueue(ctx, tx, receipt) != nil || tx.Commit() != nil {
				return fail("UNAVAILABLE", "cannot replay receipt")
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fail("UNAVAILABLE", "cannot inspect receipt")
		}
	}
	return e.RequestID, reply
}
func (s *Server) requestState(ctx context.Context, key, id string, cancel bool) outcome {
	status, requested, err := s.native.store.CheckRequest(ctx, key, cancel)
	if errors.Is(err, sql.ErrNoRows) {
		return outcome{err: protocol.Err("NOT_FOUND", "no matching request")}
	}
	if err != nil {
		return outcome{err: protocol.Err("UNAVAILABLE", "cannot access request")}
	}
	data, _ := json.Marshal(map[string]any{"request_id": id, "status": status, "cancel_requested": requested})
	return outcome{result: data}
}

// A request may be cancelled on a replica other than the socket owner.
// Once dispatched, cancellation only asks the execution owner to settle it.
func (s *Server) watchCancellation(ctx context.Context, key string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTicker(100 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if requested, _ := s.native.store.Cancelled(ctx, key); requested {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(); <-done }
}
