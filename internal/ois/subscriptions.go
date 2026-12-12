package ois

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

type appSubscription struct {
	Channel   string      `json:"channel"`
	App       string      `json:"app"`
	Worker    string      `json:"worker"`
	Service   string      `json:"service"`
	Event     string      `json:"event"`
	Source    EventSource `json:"source"`
	Principal string      `json:"principal"`
}

func (s *Server) eventSourceLocked(service, event, bearer string, secure bool) (EventSource, bool) {
	svc, _, err := s.accessedServiceLocked(service, bearer, secure, false)
	if err == nil {
		for _, e := range svc.Events {
			if e.Name == event {
				return e.Source, true
			}
		}
	}
	return EventSource{}, false
}
func (s *Server) subscriberLocked(sub appSubscription) (EventSource, string, bool) {
	consumer := s.state.Channels[sub.Channel].AppConsumers[sub.App]
	token := os.Getenv(consumer.CredentialEnv)
	if !slices.Contains(consumer.Services, sub.Service) || token == "" {
		return EventSource{}, "", false
	}
	src, ok := s.eventSourceLocked(sub.Service, sub.Event, token, true)
	principal := secretDigest(token)
	return src, principal, ok && (sub.Principal == "" || (sub.Principal == principal && src == sub.Source))
}

func (c *connection) changeSubscription(f protocol.Frame) outcome {
	s := c.s
	if s.native == nil || !validID(f.WorkerID) {
		return outcome{err: protocol.Err("UNAVAILABLE", "subscriptions require Core and a registered worker")}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live[c.channel] != c {
		return outcome{err: protocol.Err("CHANNEL_UNAVAILABLE", "connection closed")}
	}
	next := cloneState(s.state)
	id := f.SubscriptionID
	if f.Type == "subscribe" {
		sub := appSubscription{Channel: c.channel, App: f.App, Worker: f.WorkerID, Service: f.Service, Event: f.Event}
		source, principal, ok := s.subscriberLocked(sub)
		if !ok {
			return outcome{err: protocol.Err("FORBIDDEN", "event source not granted")}
		}
		sub.Source, sub.Principal = source, principal
		id = "sub_" + storage.Digest(c.channel, f.App, f.WorkerID, f.Service, f.Event, f.ChildID)
		if len(next.AppSubscriptions) >= 1024 && next.AppSubscriptions[id].Channel == "" {
			return outcome{err: protocol.Err("CAPACITY_EXCEEDED", "subscription limit reached")}
		}
		next.AppSubscriptions[id] = sub
	} else {
		sub, ok := next.AppSubscriptions[id]
		if !ok || sub.Channel != c.channel || sub.App != f.App || sub.Worker != f.WorkerID {
			return outcome{err: protocol.Err("FORBIDDEN", "subscription owner mismatch")}
		}
		delete(next.AppSubscriptions, id)
	}
	if err := s.saveLocked(next); err != nil {
		return outcome{err: protocol.Err("UNAVAILABLE", "retry subscription update")}
	}
	s.state = next
	result, _ := json.Marshal(map[string]any{"subscription_id": id, "active": f.Type == "subscribe"})
	return outcome{result: result}
}

func (s *Server) stageEvent(ctx context.Context, tx *sql.Tx, src EventSource, id string, payload map[string]any, body []byte) error {
	ns := s.native.store.Namespace
	var seq int64
	err := tx.QueryRowContext(ctx, "INSERT INTO loom_ois_event_head(ns,seq) VALUES($1,1) ON CONFLICT(ns) DO UPDATE SET seq=loom_ois_event_head.seq+1 RETURNING seq", ns).Scan(&seq)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO loom_ois_events(ns,seq,source,event_id,payload) VALUES($1,$2,$3,$4,$5)", ns, seq, s.originLocked(src), id, string(body))
	if err != nil {
		return err
	}
	for slug, sub := range s.state.AppSubscriptions {
		if sub.Source != src {
			continue
		}
		_, principal, ok := s.subscriberLocked(sub)
		if !ok {
			if err := s.stageDelivery(ctx, tx, id, slug, sub.Worker, "", "FORBIDDEN"); err != nil {
				return err
			}
			continue
		}
		// Channel selects the owner. Worker identity is rechecked at the OIC.
		dst := Source{Channel: sub.Channel, App: sub.App}
		job := localJob{EventID: id, Subscription: slug, Source: src, Revision: sub.Worker, Request: execRequest{ExpectedSource: &dst, Arguments: payload}}
		request := storage.Digest("app", id, slug)
		if _, err := s.queueLocal(ctx, tx, job, principal, request); err != nil {
			return err
		}
		if err := s.stageDelivery(ctx, tx, id, slug, sub.Worker, request, ""); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) dispatchEvent(ctx context.Context, w storage.Work, job localJob) (string, outcome) {
	reject := func(code, msg string) (string, outcome) { return "", outcome{err: protocol.Err(code, msg)} }
	s.mu.Lock()
	sub := s.state.AppSubscriptions[job.Subscription]
	src, principal, ok := s.subscriberLocked(sub)
	if !ok || job.Revision != sub.Worker || principal != w.Principal || src != job.Source {
		s.mu.Unlock()
		return reject("FORBIDDEN", "subscription changed or revoked")
	}
	conn := s.live[sub.Channel]
	if conn == nil || !conn.registered {
		s.mu.Unlock()
		return reject("OWNERSHIP_CHANGED", "subscriber offline")
	}
	id := protocol.ID("evt_")
	p := &pendingCall{conn: conn, done: make(chan outcome, 1)}
	s.pending[id] = p
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.pending, id); s.mu.Unlock() }()
	ctx, cancel := context.WithDeadline(ctx, *w.Command.Deadline)
	defer cancel()
	frame := protocol.Frame{Type: "event", CallID: id, EventID: job.EventID, SubscriptionID: job.Subscription, Service: sub.Service, Event: sub.Event, App: sub.App, WorkerID: sub.Worker, Payload: job.Request.Arguments}
	data, err := protocol.MarshalFrame(frame, false)
	if err != nil {
		return reject("RESULT_TOO_LARGE", "event exceeds transport limit")
	}
	if err := s.checkDispatch(context.WithValue(ctx, nativeCommandKey{}, w), conn); err != nil {
		return "", outcome{err: err}
	}
	if err := conn.sendMessage(data); err != nil {
		conn.close()
		return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "event delivery unconfirmed")}
	}
	select {
	case result := <-p.done:
		return id, result
	case <-ctx.Done():
		return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "subscriber did not confirm")}
	case <-time.After(duration(s.cfg.Server.RequestTimeoutMS)):
		return id, outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "subscriber timeout")}
	}
}
