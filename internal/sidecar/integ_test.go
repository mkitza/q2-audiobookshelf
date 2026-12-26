package sidecar

// The integration test against a real Audiobookshelf and the deployed sidecar. Read-only on
// the library: it only asks for metadata and a short Range of one book's first MP3 part (the
// sidecar may encode into its own cache). Skipped unless enabled:
//
//	Q2ABS_INTEG=http://anna:28086 Q2ABS_TOKEN=<api key> \
//	Q2MP3_INTEG=http://anna:28086 go test -run Integ ./internal/sidecar/ -v
//
// Q2MP3_INTEG may name a separate sidecar origin; when unset, Q2ABS_INTEG is used (the
// reverse-proxy route deployment). The token comes from the environment and is never printed.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/abs"
)

func TestIntegSidecarParts(t *testing.T) {
	absBase, token := os.Getenv("Q2ABS_INTEG"), os.Getenv("Q2ABS_TOKEN")
	if absBase == "" {
		t.Skip("Q2ABS_INTEG not set: no real server to test against")
	}
	if token == "" {
		t.Fatal("Q2ABS_INTEG is set but Q2ABS_TOKEN is empty")
	}
	sideBase := os.Getenv("Q2MP3_INTEG")
	if sideBase == "" {
		sideBase = absBase
	}
	sideBase = strings.TrimRight(sideBase, "/")
	httpc := &http.Client{Timeout: 6 * time.Minute}

	// health is unauthenticated
	hresp, err := httpc.Get(sideBase + "/q2-audio/healthz")
	if err != nil {
		t.Fatalf("sidecar health: %v", err)
	}
	io.Copy(io.Discard, io.LimitReader(hresp.Body, 64))
	hresp.Body.Close()
	if hresp.StatusCode != http.StatusOK {
		t.Fatalf("sidecar health answered %s", hresp.Status)
	}

	// find a single-file M4B/M4A book
	c, err := abs.New(absBase, token, "q2-audiobookshelf-integ", 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	libs, err := c.Libraries(ctx)
	if err != nil {
		t.Fatalf("libraries: %v", err)
	}
	itemID := os.Getenv("Q2MP3_ITEM")
	if itemID == "" {
		for _, l := range libs {
			if l.MediaType != "book" {
				continue
			}
			items, err := c.Items(ctx, l.ID, abs.ItemsQuery{Sort: abs.SortAdded})
			if err != nil {
				t.Fatalf("items: %v", err)
			}
			for _, it := range items {
				full, err := c.Item(ctx, it.ID)
				if err != nil || len(full.Media.Tracks) != 1 {
					continue
				}
				ext := strings.ToLower(full.Media.Tracks[0].Metadata.Ext)
				if ext == "" {
					ext = strings.ToLower(full.Media.Tracks[0].ContentURL)
				}
				if strings.Contains(ext, ".m4b") || strings.Contains(ext, ".m4a") {
					itemID = full.ID
					break
				}
			}
			if itemID != "" {
				break
			}
		}
	}
	if itemID == "" {
		t.Skip("no single-file M4B/M4A book on the first items page")
	}

	do := func(method, path, rangeHdr string) (*http.Response, error) {
		req, err := http.NewRequest(method, sideBase+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if rangeHdr != "" {
			req.Header.Set("Range", rangeHdr)
		}
		return httpc.Do(req)
	}

	// the plan endpoint answers the shared planner's parts
	resp, err := do("GET", "/q2-audio/v1/items/"+itemID+"/parts", "")
	if err != nil {
		t.Fatalf("parts: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		resp.Body.Close()
		t.Fatalf("parts answered %s: %s", resp.Status, body)
	}
	var plan struct {
		ItemID   string `json:"itemId"`
		Duration float64
		Parts    []struct {
			Index    int
			Start    float64
			Duration float64
			Title    string
			Bytes    int64
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&plan); err != nil {
		resp.Body.Close()
		t.Fatalf("decode plan: %v", err)
	}
	resp.Body.Close()
	if len(plan.Parts) == 0 || plan.Duration <= 0 || plan.Parts[0].Index != 1 ||
		plan.Parts[0].Duration <= 0 || plan.Parts[0].Title == "" {
		t.Fatalf("bad sidecar plan: %+v", plan)
	}
	t.Logf("item %s: %.0f s in %d parts", itemID, plan.Duration, len(plan.Parts))

	// HEAD triggers the encode if needed and gives the exact length
	hresp, err = do("HEAD", fmt.Sprintf("/q2-audio/v1/items/%s/parts/1.mp3", itemID), "")
	if err != nil {
		t.Fatalf("part HEAD: %v", err)
	}
	hresp.Body.Close()
	if hresp.StatusCode != http.StatusOK || hresp.ContentLength <= 0 {
		t.Fatalf("part HEAD answered %s length %d", hresp.Status, hresp.ContentLength)
	}
	size := hresp.ContentLength

	// the first bytes look like MP3 (ID3 tag or an MPEG frame sync)
	resp, err = do("GET", fmt.Sprintf("/q2-audio/v1/items/%s/parts/1.mp3", itemID), "bytes=0-99")
	if err != nil {
		t.Fatalf("part range: %v", err)
	}
	head, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(head) != 100 {
		t.Fatalf("part range answered %s, %d bytes", resp.Status, len(head))
	}
	if !(len(head) >= 3 && (string(head[:3]) == "ID3" || (head[0] == 0xff && head[1]&0xe0 == 0xe0))) {
		t.Fatalf("part does not start like MP3: %x", head[:4])
	}

	// a mid-file Range answer carries the expected length and total
	if size > 1100 {
		resp, err = do("GET", fmt.Sprintf("/q2-audio/v1/items/%s/parts/1.mp3", itemID), "bytes=1000-1099")
		if err != nil {
			t.Fatalf("mid range: %v", err)
		}
		mid, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent || len(mid) != 100 ||
			!strings.Contains(resp.Header.Get("Content-Range"), fmt.Sprintf("/%d", size)) {
			t.Fatalf("mid range answered %s len %d CR %q (size %d)",
				resp.Status, len(mid), resp.Header.Get("Content-Range"), size)
		}
	}
}
