package jobs

import (
	"testing"

	"github.com/lrgalego/pictura/internal/pipeline"
)

// With planners set, they plan the storyboard and revise it; the runner's
// own model does the rest.
func TestPlannersPlanTheStoryboard(t *testing.T) {
	e := newEnv(t)
	own, planner := &opLog{AI: &pipeline.Fake{}}, &opLog{AI: &pipeline.Fake{}}
	e.r = New(e.st, own, 0)
	e.r.Planners = []pipeline.Planner{{Chat: planner}}
	_ = e.r.Analyze(e.sto.ID)
	e.mustDone("analyze")
	_ = e.r.Breakdown(e.sto.ID)
	e.mustDone("breakdown")
	pages := e.pages()
	if len(pages) == 0 {
		t.Fatal("no pages planned")
	}
	_ = e.r.AdjustPages(e.sto.ID, "tighter")
	e.mustDone("adjust pages")
	_ = e.r.AdjustPage(e.sto.ID, e.pages()[0].ID, "more rain")
	e.mustDone("adjust page")
	if planner.chats["pages"] < 2 || planner.chats["page"] != 1 || len(planner.chats) != 2 {
		t.Errorf("the planner was asked for %v, want the storyboard, its revision and one page", planner.chats)
	}
	if own.chats["pages"] != 0 || own.chats["page"] != 0 || own.chats["analysis"] == 0 {
		t.Errorf("the runner's model keeps to the rest: %v", own.chats)
	}
}
