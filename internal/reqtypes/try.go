package reqtypes

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
)

// Bounds of an accuracy run.
const (
	// MaxAccuracyRows is how many rows one run takes.
	MaxAccuracyRows = 200
	accuracyTime    = 20 * time.Second
	// accuracyHard ends a call still open, before the admin server gives up.
	accuracyHard    = 27 * time.Second
	accuracyAtATime = 4
)

func askerOf(s store.RequestTypeSettings) asker {
	return asker{orgID: s.OrgID, payKey: s.PayKeyID, answers: s.Answers, capNano: s.DailyCapNanoUSD}
}

// typed is what is sent for a text an admin typed; false when it is private.
func typed(text string) (string, bool) {
	if text == "" || found(text) {
		return "", false
	}
	out := compose(canonical.ContentView{Messages: []canonical.ViewMessage{{Role: canonical.RoleUser, Parts: []string{text}}}})
	return out, out != ""
}

// Try labels one typed text with the main model and stores nothing. private
// means the local rules stopped it and nothing was sent.
func (w *Worker) Try(ctx context.Context, s store.RequestTypeSettings, text string) (got Answer, private bool, err error) {
	send, ok := typed(text)
	if !ok {
		return Answer{}, true, nil
	}
	got, err = w.call(ctx, askerOf(s), s.Model, send)
	return got, false, err
}

// Row is one labelled example of an accuracy run.
type Row struct {
	Text       string `json:"text"`
	Difficulty string `json:"difficulty"`
	Kind       string `json:"kind"`
}

// Score is how often one answer was found.
type Score struct {
	Value        string
	Right, Total int
}

// Accuracy is the result of an accuracy run. It holds no text.
type Accuracy struct {
	Rows, Run, Unanswered, Private int
	Difficulty, Kinds              []Score
	CostNanoUSD                    int64
	// StoppedEarly means time ran out; Capped that the daily cap did.
	StoppedEarly, Capped bool
}

// Accuracy labels the rows with the main model, a few at a time, and reports
// how often each answer matched. It starts no row after 20 seconds.
func (w *Worker) Accuracy(ctx context.Context, s store.RequestTypeSettings, rows []Row) Accuracy {
	ctx, cancel := context.WithTimeout(ctx, accuracyHard)
	defer cancel()
	scores := func(list []store.RequestAnswer) []Score {
		out := make([]Score, len(list))
		for i, a := range list {
			out[i].Value = a.Value
		}
		return out
	}
	count := func(list []Score, want, got string) {
		if i := slices.IndexFunc(list, func(s Score) bool { return s.Value == want }); i >= 0 {
			list[i].Total++
			if want == got {
				list[i].Right++
			}
		}
	}
	out := Accuracy{Rows: len(rows), Difficulty: scores(s.Answers.Difficulty), Kinds: scores(s.Answers.Kinds)}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		next int
	)
	start := w.now()
	// take hands out the next row, until the rows, the time or the cap end.
	take := func() (Row, bool) {
		mu.Lock()
		defer mu.Unlock()
		if next == len(rows) || out.Capped {
			return Row{}, false
		}
		if w.now().Sub(start) >= accuracyTime || ctx.Err() != nil {
			out.StoppedEarly = true
			return Row{}, false
		}
		next++
		return rows[next-1], true
	}
	// ask recovers a panic, as handle does: the row then counts as unanswered.
	ask := func(text string) (got Answer, private bool, err error) {
		defer func() {
			if recover() != nil {
				w.log.Error("accuracy row not labelled: the call panicked", "key_id", s.PayKeyID)
				got, private, err = Answer{}, false, ErrNoAnswer
			}
		}()
		send, ok := typed(text)
		if !ok {
			return Answer{}, true, nil
		}
		got, err = w.call(ctx, askerOf(s), s.Model, send)
		return got, false, err
	}
	one := func(r Row) {
		got, private, err := ask(r.Text)
		mu.Lock()
		defer mu.Unlock()
		if errors.Is(err, ErrCapped) {
			out.Capped = true
			return
		}
		out.Run++
		out.CostNanoUSD += got.CostNanoUSD
		switch {
		case private:
			out.Private++
		case err != nil:
			out.Unanswered++
		default:
			count(out.Difficulty, r.Difficulty, got.Difficulty)
			count(out.Kinds, r.Kind, got.Kind)
		}
	}
	for range accuracyAtATime {
		wg.Go(func() {
			for r, ok := take(); ok; r, ok = take() {
				one(r)
			}
		})
	}
	wg.Wait()
	return out
}

// Price returns what model costs a label call paid by the key, and why the key
// cannot pay for it.
func (w *Worker) Price(keyID, model string) (pricing.Rates, error) {
	return w.gw.LabelPrice(keyID, model)
}
