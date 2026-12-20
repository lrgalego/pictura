package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// chat is a Chatter that fails with err or answers, noting what it was asked.
type chat struct {
	err    error
	system string
	asked  int
}

func (c *chat) ChatJSON(ctx context.Context, system, user string, images []Image, schemaName string, schema map[string]any, out any) error {
	c.system = system
	c.asked++
	return c.err
}

func TestWritersAskEachInTurn(t *testing.T) {
	ctx := context.Background()
	first, second := &chat{}, &chat{}
	ws := Writers{{Chat: first, Notes: map[string]string{"world": "Mind the props."}}, {Chat: second}}
	if err := ws.ChatJSON(ctx, designerPersona, "u", nil, "world", worldSchema, nil); err != nil || first.asked != 1 || second.asked != 0 {
		t.Fatalf("the first writer answers: %v %d %d", err, first.asked, second.asked)
	}
	if !strings.HasSuffix(first.system, "Mind the props.\n\n"+answerOnly) || strings.Count(first.system, answerOnly) != 1 {
		t.Fatalf("its notes close the prompt, before the last line: %q", first.system[len(first.system)-120:])
	}
	// Notes are for their own step only.
	_ = ws.ChatJSON(ctx, castingPersona, "u", nil, "voices", castingSchema, nil)
	if first.system != castingPersona {
		t.Fatalf("another step keeps its prompt: %q", first.system)
	}
	// A failure goes to the next writer; both failing says so.
	first.err = errors.New("down")
	if err := ws.ChatJSON(ctx, soundPersona, "u", nil, "sounds", soundsSchema, nil); err != nil || second.asked != 1 {
		t.Fatalf("the stand-in answers: %v %d", err, second.asked)
	}
	second.err = errors.New("also down")
	err := ws.ChatJSON(ctx, soundPersona, "u", nil, "sounds", soundsSchema, nil)
	if err == nil || !strings.Contains(err.Error(), "also down") || !strings.Contains(err.Error(), "asked after: down") {
		t.Fatalf("both failing: %v", err)
	}
	if err := (Writers{}).ChatJSON(ctx, "s", "u", nil, "world", nil, nil); err == nil || !strings.Contains(err.Error(), "no model is set up") {
		t.Fatalf("no writers: %v", err)
	}
	// A cancelled job does not go on to the stand-in.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	second.asked = 0
	if err := ws.ChatJSON(gone, "s", "u", nil, "world", nil, nil); err == nil || second.asked != 0 {
		t.Fatalf("cancelled: %v %d", err, second.asked)
	}
}

func TestWithNotes(t *testing.T) {
	if got := withNotes("Be brief.", "Check twice."); got != "Be brief.\n\nCheck twice." {
		t.Fatalf("a prompt with another ending: %q", got)
	}
	if got := withNotes("x", ""); got != "x" {
		t.Fatalf("no notes: %q", got)
	}
	// Every text prompt ends the same way, so notes find their place, and
	// every note is for a step that exists.
	for name, p := range map[string]string{"analyst": analystPersona, "designer": designerPersona, "casting": castingPersona, "sound": soundPersona} {
		if !strings.HasSuffix(p, answerOnly) {
			t.Errorf("the %s prompt does not end with %q", name, answerOnly)
		}
	}
	steps := map[string]bool{"analysis": true, "characters": true, "world": true, "voices": true, "sounds": true, "line": true}
	for _, notes := range []map[string]string{LunaNotes, HaikuWriterNotes} {
		for step := range notes {
			if !steps[step] {
				t.Errorf("notes for an unknown step %q", step)
			}
		}
	}
}
