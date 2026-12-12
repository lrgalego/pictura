package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"unicode"

	"github.com/lrgalego/pictura/internal/store"
)

// Planner is a model that plans the storyboard, and how it has to be asked.
type Planner struct {
	Chat Chatter
	// Notes close the prompt for a model that slips where the others do
	// not (HaikuNotes).
	Notes string
}

// HaikuNotes are for Claude Haiku. On the prompt alone it left a short
// script's last page with two panels in three plans of seven and shortened
// a cast name ("Silas" for Silas Spires) all through a long one.
const HaikuNotes = `Check these before you answer; they are where your plans slip:
- Every page has at least three panels, the last page too. A short script still fills each of its pages: when a page would hold one or two panels, give a beat on it a panel of its own (the place as the scene opens, a reaction in close-up, the closing image) rather than leaving the page thin.
- Speakers and characters carry the name the cast list gives them, whole ("Silas Spires", never "Silas").
- The page count is within the range given: count the pages before you finish, and when there are too many, plan again with fuller pages.
- No quoted line of the script is left out, the short ones included, and the script's last line is on the last page.`

// personaEnd closes the storyboard prompt; a planner's notes go before it.
const personaEnd = "\n\nUse only the given cast for characters on the page. Answer only with JSON matching the schema."

func (p Planner) persona() string {
	if p.Notes == "" {
		return breakdownPersona
	}
	return strings.TrimSuffix(breakdownPersona, personaEnd) + "\n\n" + p.Notes + personaEnd
}

// planned asks each planner in turn until one answers: a story still gets
// its storyboard when the usual planner is down, out of credits or answers
// nonsense.
func planned[T any](ctx context.Context, planners []Planner, ask func(Planner) (T, error)) (T, error) {
	var none T
	failed := errors.New("no model is set up to plan the storyboard")
	for i, p := range planners {
		got, err := ask(p)
		if err == nil {
			return got, nil
		}
		if ctx.Err() != nil {
			return none, err
		}
		if i > 0 {
			err = fmt.Errorf("%w (asked after: %v)", err, failed)
		}
		failed = err
		if i < len(planners)-1 {
			log.Printf("storyboard: %v — asking the next planner", err)
		}
	}
	return none, failed
}

// pages asks for a whole storyboard once.
func (p Planner) pages(ctx context.Context, user string) ([]PageSpec, error) {
	var out struct {
		Pages []PageSpec `json:"pages"`
	}
	if err := p.Chat.ChatJSON(ctx, p.persona(), user, nil, "pages", pagesSchema, &out); err != nil {
		return nil, err
	}
	if len(out.Pages) == 0 {
		return nil, fmt.Errorf("the model returned no pages")
	}
	renumber(out.Pages)
	return out.Pages, nil
}

// Breakdown plans the pages of the book in one pass, checked here rather
// than by a second model: a plan that breaks a rule a program can count is
// asked for once more, and the sounder of the two is kept. With the prompt
// as it is that took a storyboard from two calls to one and a bit, and an
// editor model found nothing more to fix.
func Breakdown(ctx context.Context, planners []Planner, story *store.Story, chars []*store.Character, world []*store.Element) ([]PageSpec, error) {
	lo, hi := pageRange(story.Script)
	user := fmt.Sprintf("Title: %s\nLogline: %s\nWorld: %s\nArt direction: %s\n\nCAST:\n%s%s\n\nThis script needs between %d and %d pages; pick the count the story needs within that range.\n\nSCRIPT:\n%s",
		story.Title, story.Logline, story.World, StyleBySlug(story.Style).Direction, describeCast(chars), worldBlock(world), lo, hi, story.Script)
	return planned(ctx, planners, func(p Planner) ([]PageSpec, error) {
		first, err := p.pages(ctx, user)
		if err != nil {
			return nil, err
		}
		first = settle(first, chars, lo)
		faults := boardFaults(first, story.Script, lo, hi)
		if len(faults) == 0 {
			return first, nil
		}
		second, err := p.pages(ctx, user+replan(faults))
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			log.Printf("storyboard: the second plan failed (%v) — the first stands with %d faults", err, len(faults))
			return first, nil
		}
		second = settle(second, chars, lo)
		if left := boardFaults(second, story.Script, lo, hi); len(left) < len(faults) {
			return second, nil
		}
		return first, nil
	})
}

// AdjustBreakdown revises every page according to feedback. The writer's
// word stands: the revision is not checked against the rules.
func AdjustBreakdown(ctx context.Context, planners []Planner, story *store.Story, chars []*store.Character, world []*store.Element, pages []*store.Page, feedback string) ([]PageSpec, error) {
	user := fmt.Sprintf("Title: %s\nWorld: %s\nArt direction: %s\n\nCAST:\n%s%s\n\nCURRENT PAGES:\n%s\n\nWRITER'S FEEDBACK:\n%s\n\nReturn the full revised page list applying the feedback; keep pages the feedback does not touch as they are.\n\nSCRIPT (for reference):\n%s",
		story.Title, story.World, StyleBySlug(story.Style).Direction, describeCast(chars), worldBlock(world), describePages(pages), feedback, story.Script)
	return planned(ctx, planners, func(p Planner) ([]PageSpec, error) {
		revised, err := p.pages(ctx, user)
		if err != nil {
			return nil, err
		}
		nameCast(revised, chars)
		return revised, nil
	})
}

// AdjustPage revises a single page according to feedback.
func AdjustPage(ctx context.Context, planners []Planner, story *store.Story, chars []*store.Character, world []*store.Element, page *store.Page, feedback string) (*PageSpec, error) {
	user := fmt.Sprintf("Title: %s\nWorld: %s\nArt direction: %s\n\nCAST:\n%s%s\n\nPAGE %d:\n%s\n\nWRITER'S FEEDBACK:\n%s\n\nReturn this one page revised per the feedback, same page number.",
		story.Title, story.World, StyleBySlug(story.Style).Direction, describeCast(chars), worldBlock(world), page.Number, describePage(page), feedback)
	return planned(ctx, planners, func(p Planner) (*PageSpec, error) {
		var out struct {
			Page PageSpec `json:"page"`
		}
		if err := p.Chat.ChatJSON(ctx, p.persona(), user, nil, "page", singlePageSchema, &out); err != nil {
			return nil, err
		}
		out.Page.Number = page.Number
		for i := range out.Page.Panels {
			out.Page.Panels[i].Number = i + 1
		}
		nameCast([]PageSpec{out.Page}, chars)
		return &out.Page, nil
	})
}

// ---------- what a program can put right ----------

// settle puts right what needs no model: a cast name written short, and a
// last page left with a panel or two.
func settle(pages []PageSpec, chars []*store.Character, lo int) []PageSpec {
	nameCast(pages, chars)
	return fillLastPage(pages, lo)
}

// nameCast writes every speaker and character the way the cast list
// does: the voices and the character sheets are found by name, and a model
// now and then shortens one ("Silas" for Silas Spires) or changes its
// case. A name that could be two cast members, or is nobody's, is left.
func nameCast(pages []PageSpec, chars []*store.Character) {
	fix := func(name string) string {
		words := strings.Fields(strings.ToLower(name))
		if len(words) == 0 {
			return name
		}
		found := ""
		for _, c := range chars {
			cast := strings.Fields(strings.ToLower(c.Name))
			if strings.Join(cast, " ") == strings.Join(words, " ") {
				return c.Name
			}
			if within(words, cast) {
				if found != "" {
					return name
				}
				found = c.Name
			}
		}
		if found != "" {
			return found
		}
		return name
	}
	for _, p := range pages {
		for i := range p.Panels {
			pn := &p.Panels[i]
			for j := range pn.Characters {
				pn.Characters[j] = fix(pn.Characters[j])
			}
			for j := range pn.Dialogue {
				pn.Dialogue[j].Character = fix(pn.Dialogue[j].Character)
			}
		}
	}
}

// within reports whether short is a run of whole words inside long.
func within(short, long []string) bool {
	for i := 0; i+len(short) <= len(long); i++ {
		if strings.Join(long[i:i+len(short)], " ") == strings.Join(short, " ") {
			return true
		}
	}
	return false
}

// fillLastPage gives a last page of one or two panels the closing panels
// of the page before it, or joins the two when that page has none to
// spare: the commonest slip of a plan, and one that needs no second plan.
func fillLastPage(pages []PageSpec, lo int) []PageSpec {
	n := len(pages)
	if n < 2 {
		return pages
	}
	last, prev := &pages[n-1], &pages[n-2]
	need := minPanels - len(last.Panels)
	switch {
	case need <= 0:
		return pages
	case len(prev.Panels)-need >= minPanels:
		cut := len(prev.Panels) - need
		last.Panels = append(append([]store.Panel{}, prev.Panels[cut:]...), last.Panels...)
		prev.Panels = prev.Panels[:cut]
	case len(prev.Panels)+len(last.Panels) <= maxPanels && n-1 >= lo:
		prev.Panels = append(prev.Panels, last.Panels...)
		prev.Summary = strings.TrimSpace(prev.Summary + " " + last.Summary)
		pages = pages[:n-1]
	default:
		return pages
	}
	renumber(pages)
	return pages
}

// ---------- what a program can count ----------

const (
	minPanels   = 3 // a page
	maxPanels   = 6
	maxSpeakers = 2 // a panel
	maxBalloons = 3
)

// boardFaults lists where a plan breaks the rules a program can count:
// the page count, the panels on a page, the speakers and balloons in a
// panel, and the script's quoted lines that no balloon carries. One line
// lost in fifty is let pass, as long as the story still reaches its last
// one: a plan that trims that little is not worth planning again.
func boardFaults(pages []PageSpec, script string, lo, hi int) []string {
	var faults []string
	if n := len(pages); n < lo || n > hi {
		faults = append(faults, fmt.Sprintf("the plan has %d pages; the range is %d to %d", n, lo, hi))
	}
	for _, p := range pages {
		if n := len(p.Panels); n < minPanels || n > maxPanels {
			faults = append(faults, fmt.Sprintf("page %d has %d panels; a page holds %d to %d", p.Number, n, minPanels, maxPanels))
		}
		for _, pn := range p.Panels {
			var speakers []string
			for _, l := range pn.Dialogue {
				name := strings.TrimSpace(l.Character)
				if !containsFold(speakers, name) {
					speakers = append(speakers, name)
				}
			}
			if len(speakers) > maxSpeakers {
				faults = append(faults, fmt.Sprintf("page %d panel %d has %d speakers (%s); a panel holds two at most, and the next voice opens a new panel", p.Number, pn.Number, len(speakers), strings.Join(speakers, ", ")))
			}
			if n := len(pn.Dialogue); n > maxBalloons {
				faults = append(faults, fmt.Sprintf("page %d panel %d has %d balloons; a panel holds three at most", p.Number, pn.Number, n))
			}
		}
	}
	quotes := scriptQuotes(script)
	var balloons []string
	for _, p := range pages {
		for _, pn := range p.Panels {
			for _, l := range pn.Dialogue {
				balloons = append(balloons, l.Text)
			}
		}
	}
	lost := lostLines(quotes, balloons)
	if n := len(lost); n > 0 && (n > max(1, len(quotes)/50) || lost[n-1] == len(quotes)-1) {
		for _, q := range lost {
			faults = append(faults, fmt.Sprintf("the script's line %q is in no balloon", quotes[q]))
		}
	}
	return faults
}

func containsFold(names []string, name string) bool {
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// replan tells a planner what its first plan got wrong. A long list is
// cut: past a dozen faults the plan needs redoing, not patching.
func replan(faults []string) string {
	const most = 12
	list := faults
	if len(list) > most {
		list = append(append([]string{}, faults[:most]...), fmt.Sprintf("and %d more of the same", len(faults)-most))
	}
	return "\n\nA first plan of this script broke the rules in the places below. Plan the whole storyboard again from the script's first line, every rule kept, so that none of these happens:\n- " + strings.Join(list, "\n- ")
}

var quotedLine = regexp.MustCompile(`"([^"]{1,600}?)"|“([^”]{1,600}?)”`)

// scriptQuotes are the script's quoted lines, in order. A script that
// quotes nothing (a screenplay's "MARA: Hello?") has none, and its lines
// go unchecked.
func scriptQuotes(script string) []string {
	var out []string
	for _, m := range quotedLine.FindAllStringSubmatch(script, -1) {
		q := strings.TrimSpace(m[1] + m[2])
		if len(words(q)) > 0 {
			out = append(out, q)
		}
	}
	return out
}

// words are a line's words in lower case, punctuation gone: what is left
// to compare when a balloon trims a line or joins two.
func words(s string) []string {
	s = strings.NewReplacer("’", "'", "‘", "'").Replace(strings.ToLower(s))
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\'' })
}

// lostLines are the quoted lines (by index) the balloons do not carry.
// Lines and balloons are laid side by side as two runs of words and
// matched in order, so a line trimmed to bubble length, split over two
// balloons or joined with its neighbour still counts as kept when half its
// words are there; a line the plan moved elsewhere counts too when one
// balloon has most of it. A lone matching word is chance ("the", "you"),
// unless the line is a word or two long.
func lostLines(quotes, balloons []string) []int {
	if len(quotes) == 0 {
		return nil
	}
	var script, board []string
	var owner []int // the quote each script word belongs to
	qw := make([][]string, len(quotes))
	for i, q := range quotes {
		qw[i] = words(q)
		script = append(script, qw[i]...)
		for range qw[i] {
			owner = append(owner, i)
		}
	}
	bw := make([][]string, len(balloons))
	for i, b := range balloons {
		bw[i] = words(b)
		board = append(board, bw[i]...)
	}
	if len(script)*len(board) > 25_000_000 {
		return nil // a script too long to lay out in memory goes unchecked
	}
	hit := make([]int, len(quotes))
	for _, k := range sharedRuns(script, board) {
		if k.n >= 2 || len(qw[owner[k.a]]) <= 2 {
			for i := 0; i < k.n; i++ {
				hit[owner[k.a+i]]++
			}
		}
	}
	var lost []int
	for q, w := range qw {
		if hit[q] > 0 && 2*hit[q] >= len(w) {
			continue
		}
		best := 0
		for _, b := range bw {
			got := 0
			for _, k := range sharedRuns(w, b) {
				if k.n >= 2 || len(w) <= 2 {
					got += k.n
				}
			}
			best = max(best, got)
		}
		if best == 0 || 10*best < 6*len(w) {
			lost = append(lost, q)
		}
	}
	return lost
}

// run is n words in a row that two texts share, from a in one and b in
// the other.
type run struct{ a, b, n int }

// sharedRuns are the runs of words a and b share in the same order: their
// longest common subsequence, cut where it breaks off in either.
func sharedRuns(a, b []string) []run {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return nil
	}
	// lcs[i*(m+1)+j] is the longest common subsequence of a[i:] and b[j:].
	lcs := make([]uint16, (n+1)*(m+1))
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i*(m+1)+j] = lcs[(i+1)*(m+1)+j+1] + 1
			} else {
				lcs[i*(m+1)+j] = max(lcs[(i+1)*(m+1)+j], lcs[i*(m+1)+j+1])
			}
		}
	}
	var runs []run
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case a[i] == b[j]:
			if k := len(runs) - 1; k >= 0 && runs[k].a+runs[k].n == i && runs[k].b+runs[k].n == j {
				runs[k].n++
			} else {
				runs = append(runs, run{i, j, 1})
			}
			i, j = i+1, j+1
		case lcs[(i+1)*(m+1)+j] >= lcs[i*(m+1)+j+1]:
			i++
		default:
			j++
		}
	}
	return runs
}
