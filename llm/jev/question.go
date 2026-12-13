package jev

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
)

// Limits the service enforces on questions; Decide checks them first so a
// mistake fails without a round trip.
const (
	// MaxChoices is the largest number of options of a Choice question.
	MaxChoices = 255
	// MaxScoreLevels is the largest number of levels of a Score question.
	MaxScoreLevels = 10
)

// Question is a typed question for [Client.Decide]. The implementations are
// [NoulQuestion], [ChoiceQuestion] and [ScoreQuestion]; build them with
// [Noul], [Choice] and [Score]. Keep the value you built and call its
// Answer method on the [Result] to read a typed answer.
type Question interface {
	// Name is the key under which the question is sent and its answer
	// comes back. It is chosen by the caller and never reaches the model.
	Name() string

	wire() (wireQuestion, error)
}

type wireQuestion struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

// NoulQuestion asks a yes/no question and gets back the probability of yes.
// Build it with [Noul]. It is a plain value, safe for concurrent use.
type NoulQuestion struct {
	name, instructions string
	yes, no            string
}

// Noul builds a yes/no question named name. instructions is the question
// or statement to evaluate, such as "Is this message about billing?".
func Noul(name, instructions string) NoulQuestion {
	return NoulQuestion{name: name, instructions: instructions}
}

// WithCriteria returns q with a description of what counts as a yes answer
// and what counts as a no answer; either may be empty.
func (q NoulQuestion) WithCriteria(yes, no string) NoulQuestion {
	q.yes, q.no = yes, no
	return q
}

// Name implements [Question].
func (q NoulQuestion) Name() string { return q.name }

func (q NoulQuestion) wire() (wireQuestion, error) {
	w := wireQuestion{Type: "noul", Instructions: q.instructions}
	if q.yes != "" || q.no != "" {
		c := map[string]string{}
		if q.yes != "" {
			c["true"] = q.yes
		}
		if q.no != "" {
			c["false"] = q.no
		}
		w.Criteria, _ = json.Marshal(c) // a map of strings always encodes
	}
	return w, nil
}

// Answer reads q's answer from r. It returns [ErrNoAnswer] when r has none
// and [ErrAnswerMismatch] when it is not a Noul answer.
func (q NoulQuestion) Answer(r *Result) (NoulAnswer, error) {
	var w struct {
		Type string   `json:"type"`
		Noul *float64 `json:"noul"`
	}
	raw, err := r.decode(q.name, "noul", &w)
	if err != nil {
		return NoulAnswer{}, err
	}
	if w.Noul == nil {
		return NoulAnswer{}, mismatch(q.name, "noul answer has no noul value")
	}
	return NoulAnswer{Probability: *w.Noul, Raw: raw}, nil
}

// NoulAnswer is the answer to a [NoulQuestion].
type NoulAnswer struct {
	// Probability is the probability of a yes (true) answer, 0 to 1; values
	// near 0.5 mean the model is unsure.
	Probability float64
	// Raw is the answer exactly as the service sent it, including fields
	// this version does not know.
	Raw json.RawMessage
}

// Yes reports whether the probability of yes is at least threshold.
func (a NoulAnswer) Yes(threshold float64) bool { return a.Probability >= threshold }

// Case is one option of a [Choice] question: its value and a description of
// when it applies. Build it with [Opt].
type Case[T ~string] struct {
	// Value is the option's name, sent to and returned by the service.
	Value T
	// When describes when the option applies. An empty description makes
	// the model judge the option by its name alone.
	When string
}

// Opt builds a [Case]: opt(Calm, "A neutral or polite message").
func Opt[T ~string](value T, when string) Case[T] { return Case[T]{Value: value, When: when} }

// ChoiceQuestion selects one option out of a closed set of T values. Build
// it with [Choice]. It is a plain value, safe for concurrent use.
type ChoiceQuestion[T ~string] struct {
	name, instructions string
	cases              []Case[T]
}

// Choice builds a question named name that picks one of cases. T is
// usually a string-based enum type, so answers come back as the same
// constants you passed in. The service allows 1 to [MaxChoices] options;
// values must be non-empty and distinct.
func Choice[T ~string](name, instructions string, cases ...Case[T]) ChoiceQuestion[T] {
	return ChoiceQuestion[T]{name: name, instructions: instructions, cases: append([]Case[T](nil), cases...)}
}

// Name implements [Question].
func (q ChoiceQuestion[T]) Name() string { return q.name }

func (q ChoiceQuestion[T]) wire() (wireQuestion, error) {
	if n := len(q.cases); n == 0 || n > MaxChoices {
		return wireQuestion{}, questionErr("choice %q has %d options, need 1 to %d", q.name, n, MaxChoices)
	}
	crit := make(map[string]string, len(q.cases))
	for _, c := range q.cases {
		v := string(c.Value)
		if v == "" {
			return wireQuestion{}, questionErr("choice %q has an empty option value", q.name)
		}
		if _, dup := crit[v]; dup {
			return wireQuestion{}, questionErr("choice %q repeats option %q", q.name, v)
		}
		crit[v] = c.When
	}
	raw, err := json.Marshal(crit)
	if err != nil {
		return wireQuestion{}, questionErr("choice %q: %v", q.name, err)
	}
	return wireQuestion{Type: "choice", Instructions: q.instructions, Criteria: raw}, nil
}

// Answer reads q's answer from r. It returns [ErrNoAnswer] when r has none
// and [ErrAnswerMismatch] when it is not a Choice answer or names an option
// q did not offer.
func (q ChoiceQuestion[T]) Answer(r *Result) (ChoiceAnswer[T], error) {
	var w struct {
		Choice        *string            `json:"choice"`
		Confidence    float64            `json:"confidence"`
		Probabilities map[string]float64 `json:"probabilities"`
	}
	raw, err := r.decode(q.name, "choice", &w)
	if err != nil {
		return ChoiceAnswer[T]{}, err
	}
	if w.Choice == nil {
		return ChoiceAnswer[T]{}, mismatch(q.name, "choice answer has no choice value")
	}
	offered := make(map[string]bool, len(q.cases))
	for _, c := range q.cases {
		offered[string(c.Value)] = true
	}
	if !offered[*w.Choice] {
		return ChoiceAnswer[T]{}, mismatch(q.name, fmt.Sprintf("choice %q was not offered", *w.Choice))
	}
	a := ChoiceAnswer[T]{
		Value:         T(*w.Choice),
		Confidence:    w.Confidence,
		Probabilities: make(map[T]float64, len(w.Probabilities)),
		Raw:           raw,
	}
	for k, p := range w.Probabilities {
		if !offered[k] {
			return ChoiceAnswer[T]{}, mismatch(q.name, fmt.Sprintf("probability for %q, which was not offered", k))
		}
		a.Probabilities[T(k)] = p
	}
	return a, nil
}

// ChoiceAnswer is the answer to a [ChoiceQuestion].
type ChoiceAnswer[T ~string] struct {
	// Value is the option with the highest probability.
	Value T
	// Confidence is the service's confidence in Value, 0 to 1. It is not
	// the same as the probability of Value: see the Jev docs on
	// confidence.
	Confidence float64
	// Probabilities holds the probability of every option; they sum to
	// about 1.
	Probabilities map[T]float64
	// Raw is the answer exactly as the service sent it, including fields
	// this version does not know.
	Raw json.RawMessage
}

// Probability returns the probability of v, or zero when v is not an
// option.
func (a ChoiceAnswer[T]) Probability(v T) float64 { return a.Probabilities[v] }

// Ranked is one option with its probability, see [ChoiceAnswer.Ranked].
type Ranked[T ~string] struct {
	Value       T
	Probability float64
}

// Ranked returns the options from most to least probable; ties are ordered
// by value so the result is deterministic.
func (a ChoiceAnswer[T]) Ranked() []Ranked[T] {
	out := make([]Ranked[T], 0, len(a.Probabilities))
	for v, p := range a.Probabilities {
		out = append(out, Ranked[T]{v, p})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Probability != out[j].Probability {
			return out[i].Probability > out[j].Probability
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// ScoreQuestion rates the state against ordered levels. Build it with
// [Score]. It is a plain value, safe for concurrent use.
type ScoreQuestion struct {
	name, instructions string
	levels             []string
}

// Score builds a question named name that rates the state against levels,
// ordered from lowest (score 0) to highest. The service allows 1 to
// [MaxScoreLevels] levels.
func Score(name, instructions string, levels ...string) ScoreQuestion {
	return ScoreQuestion{name: name, instructions: instructions, levels: append([]string(nil), levels...)}
}

// Name implements [Question].
func (q ScoreQuestion) Name() string { return q.name }

func (q ScoreQuestion) wire() (wireQuestion, error) {
	if n := len(q.levels); n == 0 || n > MaxScoreLevels {
		return wireQuestion{}, questionErr("score %q has %d levels, need 1 to %d", q.name, n, MaxScoreLevels)
	}
	raw, err := json.Marshal(q.levels)
	if err != nil {
		return wireQuestion{}, questionErr("score %q: %v", q.name, err)
	}
	return wireQuestion{Type: "score", Instructions: q.instructions, Criteria: raw}, nil
}

// Answer reads q's answer from r. It returns [ErrNoAnswer] when r has none
// and [ErrAnswerMismatch] when it is not a Score answer or its level
// probabilities do not fit q's levels.
func (q ScoreQuestion) Answer(r *Result) (ScoreAnswer, error) {
	var w struct {
		Score         *float64           `json:"score"`
		Confidence    float64            `json:"confidence"`
		Probabilities map[string]float64 `json:"probabilities"`
	}
	raw, err := r.decode(q.name, "score", &w)
	if err != nil {
		return ScoreAnswer{}, err
	}
	if w.Score == nil {
		return ScoreAnswer{}, mismatch(q.name, "score answer has no score value")
	}
	a := ScoreAnswer{Score: *w.Score, Confidence: w.Confidence, Levels: make([]ScoreLevel, len(q.levels)), Raw: raw}
	for i, d := range q.levels {
		a.Levels[i] = ScoreLevel{Description: d, Probability: w.Probabilities[strconv.Itoa(i)]}
	}
	for k := range w.Probabilities {
		i, err := strconv.Atoi(k)
		if err != nil || strconv.Itoa(i) != k || i < 0 || i >= len(q.levels) {
			return ScoreAnswer{}, mismatch(q.name, fmt.Sprintf("probability for level %q, which was not asked", k))
		}
	}
	return a, nil
}

// ScoreAnswer is the answer to a [ScoreQuestion].
type ScoreAnswer struct {
	// Score is the expected score: the probability-weighted average of the
	// level indexes, so it may fall between whole levels (1.7 is mostly
	// level 2, some level 1).
	Score float64
	// Confidence is the service's confidence in Score, 0 to 1.
	Confidence float64
	// Levels holds the question's levels in order with their
	// probabilities.
	Levels []ScoreLevel
	// Raw is the answer exactly as the service sent it, including fields
	// this version does not know.
	Raw json.RawMessage
}

// Normalized returns Score scaled to 0..1 over the question's levels; a
// single-level question returns 0.
func (a ScoreAnswer) Normalized() float64 {
	if len(a.Levels) < 2 {
		return 0
	}
	return a.Score / float64(len(a.Levels)-1)
}

// ScoreLevel is one level of a [ScoreQuestion] with its probability.
type ScoreLevel struct {
	// Description is the level's description as the question defined it;
	// the level's score is its index in [ScoreAnswer.Levels].
	Description string
	// Probability is the probability of this level, 0 to 1.
	Probability float64
}
