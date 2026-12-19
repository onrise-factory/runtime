package harness

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAnnouncer_Announce_WritesOneJSONLine(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = r.Close() }()

	a := NewAnnouncer(w)
	if err := a.Announce(KillPoint("K3")); err != nil {
		t.Fatalf("Announce: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	want := `{"kill_point":"K3"}` + "\n"
	if string(got) != want {
		t.Errorf("line = %q, want %q", string(got), want)
	}
}

func TestAnnouncer_Status_WritesOneJSONLine(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = r.Close() }()

	a := NewAnnouncer(w)
	if err := a.Status("running"); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	want := `{"status":"running"}` + "\n"
	if string(got) != want {
		t.Errorf("line = %q, want %q", string(got), want)
	}
}

func TestAnnounce_WithAck_BlocksUntilAcked(t *testing.T) {
	annR, annW := io.Pipe()
	ackR, ackW := io.Pipe()
	defer func() { _ = annR.Close(); _ = ackW.Close() }()

	a := NewAnnouncerWithAck(annW, ackR)
	done := make(chan error, 1)
	go func() { done <- a.Announce(KillPoint("K1")) }()

	kr := NewKillReader(annR)
	if _, _, err := kr.Next(); err != nil {
		t.Fatalf("reading the announcement: %v", err)
	}

	select {
	case err := <-done:
		t.Fatalf("Announce returned before being acked (err=%v)", err)
	case <-time.After(50 * time.Millisecond):
	}

	if _, err := ackW.Write([]byte{0}); err != nil {
		t.Fatalf("writing ack: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Announce: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Announce did not return after being acked")
	}
}

func TestAnnounce_NoAck_DoesNotBlock(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = r.Close() }()

	a := NewAnnouncer(w) // no ack channel: must behave exactly as before
	done := make(chan error, 1)
	go func() { done <- a.Announce(KillPoint("K1")) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Announce: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Announce blocked with no ack channel configured")
	}
}

func TestKillReader_Next_ReturnsEachLineInOrder(t *testing.T) {
	lines := `{"kill_point":"K1"}
{"status":"running"}
{"kill_point":"K2"}
`
	kr := NewKillReader(strings.NewReader(lines))

	ev, ok, err := kr.Next()
	if err != nil || !ok {
		t.Fatalf("Next() #1 = %+v, %v, %v", ev, ok, err)
	}
	if ev.KillPoint != "K1" || ev.Status != "" {
		t.Errorf("event #1 = %+v, want kill_point=K1", ev)
	}

	ev, ok, err = kr.Next()
	if err != nil || !ok {
		t.Fatalf("Next() #2 = %+v, %v, %v", ev, ok, err)
	}
	if ev.Status != "running" || ev.KillPoint != "" {
		t.Errorf("event #2 = %+v, want status=running", ev)
	}

	ev, ok, err = kr.Next()
	if err != nil || !ok {
		t.Fatalf("Next() #3 = %+v, %v, %v", ev, ok, err)
	}
	if ev.KillPoint != "K2" {
		t.Errorf("event #3 = %+v, want kill_point=K2", ev)
	}
}

func TestKillReader_Next_EOFWhenChildCloses(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}

	kr := NewKillReader(r)

	a := NewAnnouncer(w)
	if err := a.Announce(KillPoint("K1")); err != nil {
		t.Fatalf("Announce: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ev, ok, err := kr.Next()
	if err != nil || !ok {
		t.Fatalf("Next() #1 = %+v, %v, %v", ev, ok, err)
	}
	if ev.KillPoint != "K1" {
		t.Errorf("event #1 = %+v, want kill_point=K1", ev)
	}

	_, ok, err = kr.Next()
	if err != nil {
		t.Fatalf("Next() at EOF returned error: %v", err)
	}
	if ok {
		t.Errorf("Next() at EOF: ok = true, want false")
	}
}
