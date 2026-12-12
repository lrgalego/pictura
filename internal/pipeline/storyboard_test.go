package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lrgalego/pictura/internal/store"
)

// scripted answers each exchange with the next of its answers (the last
// one repeats) and keeps what it was asked.
type scripted struct {
	answers []string
	errs    []error // by exchange; nil answers
	systems []string
	users   []string
	schemas []string
}

func (s *scripted) ChatJSON(ctx context.Context, system, user string, images []Image, schemaName string, schema map[string]any, out any) error {
	n := len(s.users)
	s.systems, s.users, s.schemas = append(s.systems, system), append(s.users, user), append(s.schemas, schemaName)
	if n < len(s.errs) && s.errs[n] != nil {
		return s.errs[n]
	}
	return json.Unmarshal([]byte(s.answers[min(n, len(s.answers)-1)]), out)
}

// board is a storyboard answer: a page per argument, a panel per line of
// it, balloons as "Speaker: text" joined by " / ".
func board(pages ...string) string {
	var out []PageSpec
	for _, page := range pages {
		p := PageSpec{Title: "t"}
		for _, panel := range strings.Split(page, "\n") {
			pn := store.Panel{Shot: "wide", Description: "d"}
			for _, l := range strings.Split(panel, " / ") {
				if who, text, ok := strings.Cut(l, ": "); ok {
					pn.Dialogue = append(pn.Dialogue, store.Line{Character: who, Text: text})
				}
			}
			p.Panels = append(p.Panels, pn)
		}
		out = append(out, p)
	}
	raw, _ := json.Marshal(map[string]any{"pages": out})
	return string(raw)
}

const picnic = `Ash unpacked the basket. "Who took the last sandwich?" he asked.
"Not me," said Emmy.
"Same."
Silas Spires looked away. "I was hungry. It was a very long walk from the station, you know."
"Then you carry the basket home," said Ash.`

func picnicStory() (*store.Story, []*store.Character) {
	st := story()
	st.Script = picnic
	return st, []*store.Character{{Name: "Ash"}, {Name: "Emmy"}, {Name: "Silas Spires"}}
}

// sound keeps every line, two speakers a panel, three pages of three.
var sound = board(
	"Ash: Who took the last sandwich?\n-\n-",
	"Emmy: Not me. / Silas: Same.\n-\n-",
	"Silas Spires: I was hungry. It was a very long walk from the station.\n-\nASH: Then you carry the basket home.",
)

// crowded puts three voices in a panel and loses the last line.
var crowded = board(
	"Ash: Who took the last sandwich? / Emmy: Not me. / Silas Spires: Same.\n-\n-",
	"Silas Spires: I was hungry. It was a very long walk from the station, you know.\n-\n-",
	"-\n-\n-",
)

func TestBreakdownPlansOnceWhenThePlanIsSound(t *testing.T) {
	st, cast := picnicStory()
	m := &scripted{answers: []string{sound}}
	pages, err := Breakdown(context.Background(), by(m), st, cast, nil)
	if err != nil || len(m.users) != 1 || len(pages) != 3 {
		t.Fatalf("one exchange for a sound plan: %d exchanges, %d pages, %v", len(m.users), len(pages), err)
	}
	if pages[2].Number != 3 || pages[2].Panels[2].Number != 3 {
		t.Fatalf("pages and panels are numbered here: %+v", pages[2])
	}
	if who := pages[1].Panels[0].Dialogue[1].Character; who != "Silas Spires" {
		t.Fatalf("a cast name written short is written whole: %q", who)
	}
	if who := pages[2].Panels[2].Dialogue[0].Character; who != "Ash" {
		t.Fatalf("a cast name keeps the cast list's case: %q", who)
	}
}

func TestBreakdownAsksAgainAndKeepsTheSounderPlan(t *testing.T) {
	ctx := context.Background()
	st, cast := picnicStory()

	m := &scripted{answers: []string{crowded, sound}}
	pages, err := Breakdown(ctx, by(m), st, cast, nil)
	if err != nil || len(m.users) != 2 || len(pages[0].Panels[0].Dialogue) != 1 {
		t.Fatalf("a plan that breaks the rules is asked for again and the sound one kept: %d exchanges, %+v %v", len(m.users), pages, err)
	}
	for _, want := range []string{"A first plan of this script broke the rules", "page 1 panel 1 has 3 speakers (Ash, Emmy, Silas Spires)", `the script's line "Then you carry the basket home," is in no balloon`} {
		if !strings.Contains(m.users[1], want) {
			t.Fatalf("the second ask names what went wrong, missing %q:\n%s", want, m.users[1])
		}
	}
	if !strings.HasPrefix(m.users[1], m.users[0]) {
		t.Fatal("the second ask is the first with the faults after it")
	}

	m = &scripted{answers: []string{crowded, board("Ash: Hello.")}}
	if pages, err = Breakdown(ctx, by(m), st, cast, nil); err != nil || len(m.users) != 2 || len(pages) != 3 {
		t.Fatalf("a second plan that is no better leaves the first standing: %+v %v", pages, err)
	}

	m = &scripted{answers: []string{crowded}, errs: []error{nil, errors.New("boom")}}
	if pages, err = Breakdown(ctx, by(m), st, cast, nil); err != nil || len(pages) != 3 {
		t.Fatalf("a second plan that fails leaves the first standing: %+v %v", pages, err)
	}

	gone, cancel := context.WithCancel(ctx)
	m = &scripted{answers: []string{crowded}, errs: []error{nil, errors.New("cancelled")}}
	cancel()
	if _, err = Breakdown(gone, by(m), st, cast, nil); err == nil {
		t.Fatal("a cancelled job does not come back with half the work")
	}
}

func TestBreakdownStandIn(t *testing.T) {
	ctx := context.Background()
	st, cast := picnicStory()
	down := &scripted{errs: []error{errors.New("openai: out of credits")}, answers: []string{sound}}
	haiku := &scripted{answers: []string{sound}}
	pages, err := Breakdown(ctx, []Planner{{Chat: down}, {Chat: haiku, Notes: HaikuNotes}}, st, cast, nil)
	if err != nil || len(pages) != 3 || len(down.users) != 1 || len(haiku.users) != 1 {
		t.Fatalf("the stand-in plans when the first planner fails: %v", err)
	}
	if down.systems[0] != breakdownPersona {
		t.Fatal("the first planner gets the prompt as it is")
	}
	if got := haiku.systems[0]; !strings.Contains(got, "\n\n"+HaikuNotes+personaEnd) || !strings.HasPrefix(got, breakdownPersona[:200]) || strings.Count(got, personaEnd) != 1 {
		t.Fatalf("the stand-in's notes close its prompt, before the last line:\n%s", got[len(got)-900:])
	}

	both := []Planner{{Chat: &scripted{errs: []error{errors.New("first down")}}}, {Chat: &scripted{errs: []error{errors.New("second down")}}}}
	if _, err = Breakdown(ctx, both, st, cast, nil); err == nil || !strings.Contains(err.Error(), "second down (asked after: first down)") {
		t.Fatalf("both failures are told: %v", err)
	}
	if _, err = Breakdown(ctx, nil, st, cast, nil); err == nil || !strings.Contains(err.Error(), "no model is set up") {
		t.Fatalf("no planner: %v", err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	second := &scripted{answers: []string{sound}}
	if _, err = Breakdown(gone, []Planner{{Chat: &scripted{errs: []error{errors.New("cancelled")}}}, {Chat: second}}, st, cast, nil); err == nil || len(second.users) != 0 {
		t.Fatal("a cancelled job asks nobody else")
	}

	// Revisions go to the stand-in too, and are not held to the rules: the
	// writer's word stands.
	down = &scripted{errs: []error{errors.New("down"), errors.New("down")}}
	haiku = &scripted{answers: []string{crowded, `{"page":{"number":9,"title":"t","panels":[{"number":4,"dialogue":[{"character":"silas","text":"Same."}]}]}}`}}
	two := []Planner{{Chat: down}, {Chat: haiku, Notes: HaikuNotes}}
	if pages, err = AdjustBreakdown(ctx, two, st, cast, nil, nil, "crowd them"); err != nil || len(haiku.users) != 1 || len(pages[0].Panels[0].Dialogue) != 3 {
		t.Fatalf("a revision is asked for once and kept as it comes: %+v %v", pages, err)
	}
	page, err := AdjustPage(ctx, two, st, cast, nil, &store.Page{Number: 2}, "shorter")
	if err != nil || page.Number != 2 || page.Panels[0].Number != 1 || page.Panels[0].Dialogue[0].Character != "Silas Spires" || haiku.schemas[1] != "page" || !strings.Contains(haiku.systems[1], HaikuNotes) {
		t.Fatalf("a page revision keeps its number and the cast's names: %+v %v", page, err)
	}
}

func counts(pages []PageSpec) string {
	var n []string
	for _, p := range pages {
		n = append(n, fmt.Sprint(len(p.Panels)))
	}
	return strings.Join(n, ",")
}

func TestFillLastPage(t *testing.T) {
	plan := func(panels ...int) []PageSpec {
		var out []PageSpec
		for i, n := range panels {
			p := PageSpec{Summary: fmt.Sprintf("s%d", i+1)}
			for j := 0; j < n; j++ {
				p.Panels = append(p.Panels, store.Panel{Description: fmt.Sprintf("p%d.%d", i+1, j+1)})
			}
			out = append(out, p)
		}
		renumber(out)
		return out
	}
	for _, c := range []struct {
		in   []int
		lo   int
		want string
	}{
		{[]int{6, 6, 1}, 3, "6,4,3"}, // the page before has panels to spare
		{[]int{5, 5, 2}, 3, "5,4,3"},
		{[]int{5, 4, 2}, 3, "5,3,3"},
		{[]int{5, 4, 1}, 2, "5,5"},   // it has none: the two join
		{[]int{5, 4, 1}, 3, "5,4,1"}, // unless that leaves too few pages
		{[]int{3, 3, 2}, 3, "3,3,2"},
		{[]int{6, 6, 3}, 3, "6,6,3"}, // nothing to put right
		{[]int{2}, 1, "2"},
	} {
		got := fillLastPage(plan(c.in...), c.lo)
		if counts(got) != c.want {
			t.Errorf("%v with at least %d pages: got %s, want %s", c.in, c.lo, counts(got), c.want)
		}
	}
	moved := fillLastPage(plan(6, 1), 1)
	if last := moved[1].Panels; last[0].Description != "p1.5" || last[1].Description != "p1.6" || last[2].Description != "p2.1" || last[0].Number != 1 || last[2].Number != 3 {
		t.Fatalf("the closing panels move over in order, renumbered: %+v", last)
	}
	joined := fillLastPage(plan(4, 1), 1)
	if joined[0].Summary != "s1 s2" || joined[0].Panels[4].Description != "p2.1" || joined[0].Panels[4].Number != 5 {
		t.Fatalf("joined pages keep both summaries and every panel: %+v", joined[0])
	}
}

func TestNameCast(t *testing.T) {
	cast := []*store.Character{{Name: "Ash"}, {Name: "Silas Spires"}, {Name: "Mr. Y"}, {Name: "Ms. Y"}}
	pages := []PageSpec{{Panels: []store.Panel{{
		Characters: []string{"silas", "ASH", "Y", ""},
		Dialogue:   []store.Line{{Character: "Spires"}, {Character: "Loud Voice"}, {Character: "Ash's Mom"}, {Character: "mr. y"}},
	}}}}
	nameCast(pages, cast)
	pn := pages[0].Panels[0]
	if got := strings.Join(pn.Characters, "|"); got != "Silas Spires|Ash|Y|" {
		t.Fatalf("characters: %s", got)
	}
	var who []string
	for _, l := range pn.Dialogue {
		who = append(who, l.Character)
	}
	if got := strings.Join(who, "|"); got != "Silas Spires|Loud Voice|Ash's Mom|Mr. Y" {
		t.Fatalf("a short or shouted cast name is the cast's; a voice outside the cast and a name two could own are left: %s", got)
	}
}

func TestBoardFaults(t *testing.T) {
	var pages struct {
		Pages []PageSpec `json:"pages"`
	}
	faults := func(answer string, lo, hi int) string {
		pages.Pages = nil
		_ = json.Unmarshal([]byte(answer), &pages)
		renumber(pages.Pages)
		return strings.Join(boardFaults(pages.Pages, picnic, lo, hi), "\n")
	}
	if got := faults(sound, 3, 5); got != "" {
		t.Fatalf("a sound plan has no faults:\n%s", got)
	}
	got := faults(board("Ash: Who took the last sandwich?\nEmmy: Not me. / emmy: Same. / Emmy: a / Emmy: b", "-\n-\n-\n-\n-\n-\n-"), 3, 5)
	for _, want := range []string{"the plan has 2 pages; the range is 3 to 5", "page 1 has 2 panels; a page holds 3 to 6", "page 2 has 7 panels", "page 1 panel 2 has 4 balloons; a panel holds three at most", `the script's line "I was hungry. It was a very long walk from the station, you know." is in no balloon`, `the script's line "Then you carry the basket home," is in no balloon`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "speakers") {
		t.Errorf("one speaker spelled two ways is one speaker:\n%s", got)
	}
	// One line lost of five is let pass, unless it is the story's last.
	if got := faults(board("Ash: Who took the last sandwich?\nEmmy: Not me.\n-", "-\n-\n-", "Silas Spires: I was hungry. It was a very long walk from the station, you know.\n-\nAsh: Then you carry the basket home."), 3, 5); got != "" {
		t.Errorf("a single lost line is not worth a second plan:\n%s", got)
	}
	if got := faults(board("Ash: Who took the last sandwich?\nEmmy: Not me.\nSilas Spires: Same.", "-\n-\n-", "Silas Spires: I was hungry. It was a very long walk from the station, you know.\n-\n-"), 3, 5); !strings.Contains(got, "Then you carry the basket home") {
		t.Errorf("the last line lost is a fault:\n%s", got)
	}
}

func TestLostLines(t *testing.T) {
	quotes := scriptQuotes(picnic + ` “Fine,” said Silas. "…"`)
	if len(quotes) != 6 || quotes[2] != "Same." || quotes[5] != "Fine," {
		t.Fatalf("quoted lines, straight or curly, wordless ones skipped: %q", quotes)
	}
	lost := func(balloons ...string) string { return fmt.Sprint(lostLines(quotes, balloons)) }
	if got := lost("Who took the last sandwich?", "Not me.", "Same.", "I was hungry. It was a very long walk from the station, you know.", "Then you carry the basket home.", "Fine."); got != "[]" {
		t.Errorf("every line kept: %s", got)
	}
	if got := lost("WHO TOOK THE LAST SANDWICH", "Not me. Same.", "I was hungry.", "It was a very long walk from the station.", "Then you carry the basket.", "Fine!"); got != "[]" {
		t.Errorf("trimmed, joined and split lines are kept: %s", got)
	}
	if got := lost("Fine.", "Then you carry the basket home.", "Who took the last sandwich?", "Same.", "Not me.", "I was hungry. It was a very long walk from the station, you know."); got != "[]" {
		t.Errorf("a line moved elsewhere is still there: %s", got)
	}
	if got := lost("Who took it?", "Not me, I was at the station, you see.", "Then I carry nothing home."); got != "[0 2 3 4 5]" {
		t.Errorf("a stray word or two in common is not the line: %s", got)
	}
	if got := lost(); got != "[0 1 2 3 4 5]" {
		t.Errorf("no balloons, every line lost: %s", got)
	}
	if lostLines(nil, []string{"Hello."}) != nil || len(scriptQuotes("MARA: Hello?")) != 0 {
		t.Error("a script that quotes nothing has no lines to lose")
	}
	long := strings.Repeat("word ", 5001)
	if lostLines([]string{long}, []string{strings.Repeat("other ", 5001)}) != nil {
		t.Error("a script too long to lay out goes unchecked")
	}
	if got := replan(make([]string, 14)); !strings.Contains(got, "and 2 more of the same") {
		t.Errorf("a long list of faults is cut: %s", got)
	}
}

func TestOrderedSchema(t *testing.T) {
	got := string(OrderedSchema(pagesSchema))
	panel := got[strings.Index(got, `"panels":`):]
	last := -1
	for _, field := range []string{`"number":`, `"shot":`, `"setting":`, `"staging":`, `"speakers":`, `"description":"The one moment`, `"characters":`, `"props":`, `"dialogue":`, `"caption":`, `"sfx":`} {
		at := strings.Index(panel, field)
		if at <= last {
			t.Fatalf("panel fields are written in the order they are required in; %s is out of place:\n%s", field, panel)
		}
		last = at
	}
	var back map[string]any
	if err := json.Unmarshal(OrderedSchema(pagesSchema), &back); err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal(pagesSchema)
	var want map[string]any
	_ = json.Unmarshal(plain, &want)
	if a, b := fmt.Sprint(back), fmt.Sprint(want); a != b {
		t.Fatalf("only the order changes:\n%s\n%s", a, b)
	}
	// A schema that has been through JSON, a stray key and a property
	// nothing requires.
	loose := map[string]any{"zeta": 1, "type": "object", "required": []any{"b", 7, "a"}, "properties": map[string]any{"a": map[string]any{"type": "string"}, "c": true, "b": map[string]any{"items": map[string]any{"type": "string"}, "type": "array"}}}
	if got := string(OrderedSchema(loose)); got != `{"type":"object","properties":{"b":{"type":"array","items":{"type":"string"}},"a":{"type":"string"},"c":true},"required":["b",7,"a"],"zeta":1}` {
		t.Fatalf("loose schema: %s", got)
	}
}
