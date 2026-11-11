package scrape

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLiveRealSite guards live network access with SECURITYNL_LIVE=1 so CI
// never hits upstream. Run manually: SECURITYNL_LIVE=1 go test ./internal/scrape/ -run Live
func TestLiveRealSite(t *testing.T) {
	if os.Getenv("SECURITYNL_LIVE") != "1" {
		t.Skip("set SECURITYNL_LIVE=1 to hit the real site")
	}
	c, err := newLiveClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, id := range []int64{961052, 961266} { // 0 and N comments
		body, err := c.FetchPosting(ctx, id)
		if err != nil {
			t.Fatalf("fetch %d: %v", id, err)
		}
		p, err := Extract(body)
		if err != nil {
			t.Fatalf("extract %d: %v", id, err)
		}
		if p.ID != id {
			t.Fatalf("extract %d got id %d", id, p.ID)
		}
		s := newSanitizer()
		res, err := s.Fragment(p.BodyHTML)
		if err != nil {
			t.Fatalf("sanitize %d: %v", id, err)
		}
		if len(res.HTML) < 50 {
			t.Fatalf("%d: body suspiciously short after sanitize: %d", id, len(res.HTML))
		}
		t.Logf("%d: title=%q comments=%d body=%d bytes, dropped urls=%d scripts=%d",
			id, p.Title, len(p.Comments), len(res.HTML), res.DroppedURLs, res.DroppedScripts)
		for _, c := range p.Comments {
			if _, err := s.Fragment(c.BodyHTML); err != nil {
				t.Fatalf("%d: comment %d sanitize: %v", id, c.ID, err)
			}
		}
		time.Sleep(2 * time.Second) // politeness
	}
}
