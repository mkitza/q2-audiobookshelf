package main

// The play intents' tests (task 1.2): each press writes its queue with the start the intent
// names, the queue's lines are relay URLs with no credentials' token in them, and a pause the
// firmware reports parks a position Continue then plays from.

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/q2spot"
)

// The queue, the .play line and the .now report are the app's own /tmp files — the ones the
// firmware reads. A test reads them right after the press that wrote them.
const (
	urlsPath = "/tmp/q2-audiobookshelf.urls"
	playPath = "/tmp/q2-audiobookshelf.play"
	nowPath  = "/tmp/q2-audiobookshelf.now"
)

func urlsHeader(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(urlsPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.SplitN(string(b), "\n", 2)[0]
}

func urlsBody(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(urlsPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func playSeq(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(playPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))[0]
}

// TestPlayIntents is one press of each intent against the fake: the queue's header carries the
// start the intent names.
func TestPlayIntents(t *testing.T) {
	fke := newBrowseFke(t)
	a := signedApp(t, fke)

	// Play from start: the queue's first track, and the toast names the streaming.
	if m := a.device(q2spot.Request{ID: "1", Op: "dplay", Args: []string{"li_8"}}); !strings.HasPrefix(m.Message, "Playing") ||
		!strings.Contains(m.Message, "streams over Wi-Fi") {
		t.Fatalf("dplay toast: %q", m.Message)
	}
	if h := urlsHeader(t); h != "#Q2URLS/1\tstart=0\tnow=1" {
		t.Fatalf("dplay header %q", h)
	}
	body := urlsBody(t)
	if !strings.Contains(body, "/s/li_8/1") || !strings.Contains(body, "/s/li_8/2") {
		t.Fatalf("relay lines: %q", body)
	}
	if strings.Contains(body, "jwt-1") {
		t.Fatal("the queue file carries the token")
	}

	// A track press plays from that track: track 2's record number is 2, its line 1.
	if m := a.device(q2spot.Request{ID: "2", Op: "dtrackplay", Args: []string{"li_8 2"}}); !strings.Contains(m.Message, "track 2") {
		t.Fatalf("dtrackplay toast: %q", m.Message)
	}
	if h := urlsHeader(t); h != "#Q2URLS/1\tstart=1\tnow=1" {
		t.Fatalf("dtrackplay header %q", h)
	}

	// Continue with a local record ahead: the firmware pauses mid-track 2 (its .now report
	// parks the position — the fake answers no progress), then Continue starts where the
	// record says.
	seq := playSeq(t)
	if err := os.WriteFile(nowPath, []byte(seq+"\t1\tpaused\t100\t300"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.player.Poll()
	if m := a.device(q2spot.Request{ID: "3", Op: "dcontinue", Args: []string{"li_8"}}); !strings.Contains(m.Message, "Continuing at") {
		t.Fatalf("dcontinue toast: %q", m.Message)
	}
	// Book time 300 + 100 is inside track 2: the queue starts at line 1.
	if h := urlsHeader(t); h != "#Q2URLS/1\tstart=1\tnow=1" {
		t.Fatalf("dcontinue header %q", h)
	}

	// A chapter press plays from the chapter's track: chapter 2 sits at track 2's offset.
	if m := a.device(q2spot.Request{ID: "4", Op: "chapterplay", Args: []string{"li_9 1"}}); !strings.Contains(m.Message, "Playing from") {
		t.Fatalf("chapterplay toast: %q", m.Message)
	}
	if h := urlsHeader(t); h != "#Q2URLS/1\tstart=1\tnow=1" {
		t.Fatalf("chapterplay header %q", h)
	}

	// The idle hold (task 2.3): a stream being read holds the app — the idle rule does not
	// fire, and the status file's hold keys follow working(). The stream is a real relay
	// fetch of a track the fake serves slowly.
	fke.mu.Lock()
	fke.slow["/li_8/t1.mp3"] = 400
	fke.mu.Unlock()
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/s/li_8/1", a.relay.Port()))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	uiWait(t, 2*time.Second, func() bool { return a.relay.Active() > 0 })
	if idleExit(time.Now().Add(-time.Hour), time.Now(), 15, a.working()) {
		t.Fatal("the idle timer fired during a stream")
	}
	<-streamDone
	uiWait(t, 2*time.Second, func() bool { return a.relay.Active() == 0 })

	// The playing page opens for the queue now playing: the place row and the actions.
	p := a.device(q2spot.Request{ID: "5", Op: "playing"})
	if !strings.Contains(rowsText(p), "Bookshelf") || !strings.Contains(rowsText(p), "Mark as Finished") {
		t.Fatalf("playing page: %s", rowsText(p))
	}
}
