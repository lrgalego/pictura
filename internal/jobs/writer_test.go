package jobs

import (
	"testing"

	"github.com/lrgalego/pictura/internal/pipeline"
)

// With writers set, they read the script and do the text work around the
// storyboard; the runner's own model is not asked for any of it.
func TestWritersDoTheTextWork(t *testing.T) {
	e := newEnv(t)
	own, writer := &opLog{AI: &pipeline.Fake{}}, &opLog{AI: &pipeline.Fake{}}
	e.r = New(e.st, own, 0)
	e.r.Writers = pipeline.Writers{{Chat: writer}}
	_ = e.r.Analyze(e.sto.ID)
	e.mustDone("analyze")
	_ = e.r.AdjustCast(e.sto.ID, "older")
	e.mustDone("adjust characters")
	_ = e.r.DesignWorld(e.sto.ID)
	e.mustDone("design world")
	if writer.chats["analysis"] != 1 || writer.chats["characters"] != 1 || writer.chats["world"] != 1 {
		t.Errorf("the writer was asked for %v, want the script, the cast revision and the world", writer.chats)
	}
	if own.chats["analysis"] != 0 || own.chats["characters"] != 0 || own.chats["world"] != 0 {
		t.Errorf("the runner's model is left out of the text work: %v", own.chats)
	}
}
