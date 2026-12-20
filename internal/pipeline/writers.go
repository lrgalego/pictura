package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
)

// Writer is a model that does the text work around the storyboard (reading
// the script, designing the world, casting the voices, planning a page's
// sounds), and how it has to be asked.
type Writer struct {
	Chat Chatter
	// Notes close a step's prompt for a model that slips there where the
	// others do not, by the step's schema name ("analysis", "world", …).
	Notes map[string]string
}

// Writers ask each writer in turn until one answers, so a step still gets
// done when the usual model is down, out of credits or answers nonsense.
// It is itself a Chatter: the steps take it as they take a single model.
type Writers []Writer

// answerOnly closes every text prompt; a writer's notes go before it.
const answerOnly = "Answer only with JSON matching the schema."

func withNotes(system, notes string) string {
	if notes == "" {
		return system
	}
	if head, ok := strings.CutSuffix(system, answerOnly); ok {
		return strings.TrimRight(head, " \n") + "\n\n" + notes + "\n\n" + answerOnly
	}
	return system + "\n\n" + notes
}

func (ws Writers) ChatJSON(ctx context.Context, system, user string, images []Image, schemaName string, schema map[string]any, out any) error {
	failed := errors.New("no model is set up for the text work")
	for i, w := range ws {
		err := w.Chat.ChatJSON(ctx, withNotes(system, w.Notes[schemaName]), user, images, schemaName, schema, out)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		if i > 0 {
			err = fmt.Errorf("%w (asked after: %v)", err, failed)
		}
		failed = err
		if i < len(ws)-1 {
			log.Printf("%s: %v — asking the next model", schemaName, err)
		}
	}
	return failed
}

// LunaNotes and HaikuWriterNotes close the text prompts for GPT-6 Luna and
// for Claude Haiku, by schema name. The prompts themselves were tuned on
// Luna, which needs a reminder only for a page's sounds: now and then it
// read lettered laughter as words and a music note as a sound effect. Haiku, on the same prompts, cast
// people the script only mentions or made up names for the unnamed, left
// a story's props out, gave a boy a woman's voice once and wrote the
// writer's instruction into a field.
var (
	LunaNotes = map[string]string{
		"sounds": `Three cases to get right:
- Lettered laughter ("HA HA HA!", "Hee hee") is a vocal, laughs, also in a sound-effect line that names no speaker.
- A sleepy or relieved "Ahhh…" is a vocal: yawns or sighs.
- A symbol that is not a word (♪, ♥, …) is never an effect: it stays in the speech around it.`,
	}
	HaikuWriterNotes = map[string]string{
		"analysis": `Check the cast one by one against the script before you answer; these are where your casts slip:
- Does this character do or say something in the script, as one individual? Remove anyone who is only named, owns something, is remembered or is heard as a voice nobody sees, and anyone picked out of a crowd the script only shows as a crowd (no "leader" or "worker" out of the coworkers).
- Is the name the script's own? An unnamed character keeps a descriptive name ("The Table-Flipper"): never give them a first name the script does not have.`,
		"characters": `Write the result, never the instruction: a new outfit is described as it is worn ("a bright yellow raincoat with a hood"), without "instead of" or "as asked".`,
		"world":      `Check before you answer: the props are listed after the places (the objects and vehicles the story hands around, rides or turns on), not left out; and every name is short, the way a panel would say it ("the glowing fountain", not "Glowing fountain picnic spot").`,
		"voices":     `Check every pick before you answer: the voice's gender and age match the character's (a boy is never given a woman's voice).`,
	}
)
