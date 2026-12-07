package jobs

import (
	"context"
	"sync"
	"testing"

	"github.com/lrgalego/pictura/internal/pipeline"
)

// opLog notes what a model client was asked for.
type opLog struct {
	pipeline.AI
	mu       sync.Mutex
	chats    map[string]int // by answer schema
	segments int
}

func (o *opLog) ChatJSON(ctx context.Context, system, user string, images []pipeline.Image, schemaName string, schema map[string]any, out any) error {
	o.mu.Lock()
	if o.chats == nil {
		o.chats = map[string]int{}
	}
	o.chats[schemaName]++
	o.mu.Unlock()
	return o.AI.ChatJSON(ctx, system, user, images, schemaName, schema, out)
}

func (o *opLog) Segment(ctx context.Context, png []byte, phrase string) ([]pipeline.Region, error) {
	o.mu.Lock()
	o.segments++
	o.mu.Unlock()
	return o.AI.Segment(ctx, png, phrase)
}

// With a letterer set, it reads the lettering off every page and nothing
// else; the runner's own model still finds the balloons and does the rest.
func TestLettererReadsThePages(t *testing.T) {
	e := newEnv(t)
	own, letterer := &opLog{AI: &pipeline.Fake{}}, &opLog{AI: &pipeline.Fake{}}
	e.r = New(e.st, own, 0)
	e.r.Letterers = []pipeline.Letterer{{Chat: letterer}}
	e.drawnBook()
	e.mustDone("narrate")

	pages := len(e.pages())
	if pages == 0 {
		t.Fatal("no pages drawn")
	}
	if len(letterer.chats) != 1 || letterer.chats["lettering"] != pages || letterer.segments != 0 {
		t.Errorf("the letterer was asked for %v and %d segmentations, want the lettering of %d pages only", letterer.chats, letterer.segments, pages)
	}
	if own.chats["lettering"] != 0 {
		t.Errorf("the runner's model read %d pages itself", own.chats["lettering"])
	}
	if own.segments != 2*pages || own.chats["sounds"] == 0 || own.chats["pages"] == 0 {
		t.Errorf("the runner's model keeps the rest: %d segmentations, chats %v", own.segments, own.chats)
	}
	lines, _ := e.st.StoryLines(e.ctx, e.sto.ID)
	if len(lines) != pages {
		t.Errorf("lines read for %d of %d pages", len(lines), pages)
	}
}
