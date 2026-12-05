package power

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTransfersKeepAwakeThenLinger(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	tr := NewTracker(DuringTransfers)
	tr.now = func() time.Time { return now }

	if tr.wantAwake() {
		t.Fatal("awake with no transfers")
	}
	inside := false
	h := tr.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		inside = tr.Active() == 1 && tr.wantAwake()
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/dl", nil))
	if !inside {
		t.Fatal("not awake during a transfer")
	}
	if tr.Active() != 0 || !tr.wantAwake() {
		t.Fatal("should linger right after the transfer")
	}
	now = now.Add(Linger + time.Second)
	if tr.wantAwake() {
		t.Fatal("still awake after the linger time")
	}
}

func TestModes(t *testing.T) {
	tr := NewTracker(AlwaysWhileOnline)
	if !tr.wantAwake() {
		t.Fatal("always mode not awake")
	}
	tr.SetMode(Never)
	tr.begin()
	if tr.wantAwake() {
		t.Fatal("never mode awake during a transfer")
	}
	tr.end()
}
