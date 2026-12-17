package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/notification"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func observeServiceLogs(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	t.Cleanup(log.ReplaceForTest(zap.New(core)))
	return logs
}

// panicEntries returns the "panic recovered" lines of where.
func panicEntries(logs *observer.ObservedLogs, where string) []observer.LoggedEntry {
	var out []observer.LoggedEntry
	for _, e := range logs.FilterMessage("panic recovered").All() {
		if e.ContextMap()["where"] == where {
			out = append(out, e)
		}
	}
	return out
}

// A panicking message is logged with its stack and the dispatcher goes on with the next message.
func TestDispatcherRecoversAndContinues(t *testing.T) {
	logs := observeServiceLogs(t)

	pk := strings.Repeat("a", 64)
	online := []byte(`{"type":"presence","event":"online","pubkey":"` + pk + `"}`)
	client := &SwitchboardClient{incoming: make(chan []byte, 3)}
	client.incoming <- online
	client.incoming <- []byte(`not json`)
	client.incoming <- online
	close(client.incoming)

	// The repositories are missing: HandleOnlineTrigger panics on every online message.
	dispatchSwitchboardMessages(client, &NotifyService{})

	entries := panicEntries(logs, "switchboard presence dispatcher")
	if len(entries) != 2 {
		t.Fatalf("want 2 recovered panics (the dispatcher must continue after the first), got %d: %+v", len(entries), logs.All())
	}
	for _, e := range entries {
		if e.Level != zapcore.ErrorLevel {
			t.Errorf("level = %s", e.Level)
		}
		if stack, _ := e.ContextMap()["stack"].(string); !strings.Contains(stack, "HandleOnlineTrigger") {
			t.Errorf("stack does not show the panicking function: %q", stack)
		}
		if id, _ := e.ContextMap()[log.OtelTraceIDKey].(string); id == "" || id == "system" {
			t.Errorf("panic line without the message's trace id: %q", id)
		}
	}
	if logs.FilterMessageSnippet("invalid payload").Len() != 1 {
		t.Errorf("the invalid message between the panics was not handled: %+v", logs.All())
	}
}

// A panicking push is counted as a failure, logged with its stack, and the collector does not wait forever; the
// failures are one line per fan-out.
func TestForwardAllRecoversPanicsAndAggregatesFailures(t *testing.T) {
	logs := observeServiceLogs(t)
	s := &NotifyService{Config: config.Env{Basic: config.Basic{MaxForwardConcurrency: 2}}}

	targets := map[string]*notification.ForwardNotification{
		"ok": {}, "fails": {}, "panics": {},
	}
	byTarget := map[*notification.ForwardNotification]string{}
	for k, v := range targets {
		byTarget[v] = k
	}
	forward := func(_ *apicontext.ApiContext, n *notification.ForwardNotification) error {
		switch byTarget[n] {
		case "fails":
			return errors.New("stream send failed")
		case "panics":
			panic("boom")
		}
		return nil
	}

	success, failure := s.forwardAll(apicontext.New(), targets, forward, "insert", "event-1")
	if success != 1 || failure != 2 {
		t.Fatalf("success=%d failure=%d, want 1 and 2", success, failure)
	}
	if n := len(panicEntries(logs, "notification forward")); n != 1 {
		t.Fatalf("want 1 recovered panic, got %d", n)
	}
	failed := logs.FilterMessageSnippet("notification push failed for 2 of 3 targets").All()
	if len(failed) != 1 || failed[0].Level != zapcore.WarnLevel || !strings.Contains(failed[0].Message, "event=event-1") {
		t.Fatalf("want one WARN line for the failures, got %+v", logs.All())
	}

	// Nothing pushed: one ERROR line.
	var calls atomic.Int32
	_, failure = s.forwardAll(apicontext.New(), map[string]*notification.ForwardNotification{"a": {}, "b": {}},
		func(*apicontext.ApiContext, *notification.ForwardNotification) error {
			calls.Add(1)
			return errors.New("down")
		}, "insert", "event-2")
	all := logs.FilterMessageSnippet("notification push failed for 2 of 2 targets").All()
	if failure != 2 || calls.Load() != 2 || len(all) != 1 || all[0].Level != zapcore.ErrorLevel {
		t.Fatalf("all failed: failure=%d, entries=%+v", failure, all)
	}
}

// A panic in a forward goroutine of forwardNotification is recovered and returned as a failure of that target.
func TestForwardNotificationRecoversPanic(t *testing.T) {
	logs := observeServiceLogs(t)

	serviceKey := nostr.GeneratePrivateKey()
	clientPub, err := nostr.GetPublicKey(nostr.GeneratePrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	s := &NotifyService{
		Config: config.Env{Basic: config.Basic{MosaviServiceNesc: serviceKey, MaxForwardConcurrency: 1}},
		// No Redis behind the client: SendForward panics.
		SwitchboardClient: &SwitchboardClient{},
	}

	err = s.forwardNotification(apicontext.New(), &notification.ForwardNotification{
		Category:      "moments",
		TargetPubkeys: []string{clientPub},
	})
	if err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("err = %v, want the panic reported as a failure", err)
	}
	if strings.Contains(err.Error(), clientPub) {
		t.Fatalf("the error contains the full pubkey: %v", err)
	}
	if n := len(panicEntries(logs, "notification forward")); n != 1 {
		t.Fatalf("want 1 recovered panic, got %d: %+v", n, logs.All())
	}
}

// A panic in the background revoke work is logged with its stack and the trace id of the request that started it.
func TestRevokeRunRecoversPanicWithTraceID(t *testing.T) {
	logs := observeServiceLogs(t)
	m := &MediaRevoker{client: &http.Client{Timeout: time.Second}, async: true}

	unbind := log.BindTraceIds("req-revoke", "")
	m.run(context.Background(), func(context.Context) { panic("boom") })
	unbind()

	deadline := time.Now().Add(5 * time.Second)
	for len(panicEntries(logs, "media revoke")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	entries := panicEntries(logs, "media revoke")
	if len(entries) != 1 {
		t.Fatalf("want 1 recovered panic, got %+v", logs.All())
	}
	f := entries[0].ContextMap()
	if f[log.OtelTraceIDKey] != "req-revoke" {
		t.Errorf("trace id = %v, want req-revoke", f[log.OtelTraceIDKey])
	}
	if stack, _ := f["stack"].(string); !strings.Contains(stack, "TestRevokeRunRecoversPanicWithTraceID") {
		t.Errorf("stack does not show the panicking function: %q", stack)
	}
}
