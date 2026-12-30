package domain_test

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/payments/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

const (
	reviewScore     = 48.5
	reviewNote      = "Customer confirmed the order by phone"
	reviewNoteLimit = 500
)

var (
	reviewOpenedAt = time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	reviewDueAt    = reviewOpenedAt.Add(72 * time.Hour)
	reviewer       = actor.Actor{Type: actor.TypeUser, ID: "5f1f9f0e-0000-4000-8000-000000000001", RequestID: "req-review"}
)

func openReview(t *testing.T) domain.Review {
	t.Helper()
	review, err := domain.NewReview(uuid.New(), uuid.New(), domain.ReviewModeMerchant, reviewScore, []string{"UNUSUAL_AMOUNT"}, reviewOpenedAt, reviewDueAt)
	if err != nil {
		t.Fatalf("NewReview: %v", err)
	}
	return review
}

func TestNewReview_OpensUnresolved(t *testing.T) {
	t.Parallel()
	intentID, merchantID := uuid.New(), uuid.New()
	reasons := []string{"UNUSUAL_AMOUNT", "VELOCITY"}
	got, err := domain.NewReview(intentID, merchantID, domain.ReviewModePlatform, reviewScore, reasons, reviewOpenedAt, reviewDueAt)
	if err != nil {
		t.Fatalf("NewReview: %v", err)
	}
	reasons[0] = "CHANGED_BY_CALLER"
	want := domain.Review{
		PaymentIntentID: intentID,
		MerchantID:      merchantID,
		Mode:            domain.ReviewModePlatform,
		Status:          domain.ReviewOpen,
		RiskScore:       reviewScore,
		RiskReasons:     []string{"UNUSUAL_AMOUNT", "VELOCITY"},
		OpenedAt:        reviewOpenedAt,
		DueAt:           reviewDueAt,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("review = %+v, want %+v", got, want)
	}
}

func TestNewReview_Validation(t *testing.T) {
	t.Parallel()
	type input struct {
		intentID, merchantID uuid.UUID
		mode                 domain.ReviewMode
		score                float64
		dueAt                time.Time
	}
	cases := map[string]struct {
		change func(*input)
		valid  bool
	}{
		"score 0 (risk unavailable)": {func(in *input) { in.score = 0 }, true},
		"score 100":                  {func(in *input) { in.score = 100 }, true},
		"nil intent":                 {func(in *input) { in.intentID = uuid.Nil }, false},
		"nil merchant":               {func(in *input) { in.merchantID = uuid.Nil }, false},
		"unknown mode":               {func(in *input) { in.mode = "nobody" }, false},
		"negative score":             {func(in *input) { in.score = -0.1 }, false},
		"score above 100":            {func(in *input) { in.score = 100.1 }, false},
		"score not a number":         {func(in *input) { in.score = math.NaN() }, false},
		"due when opened":            {func(in *input) { in.dueAt = reviewOpenedAt }, false},
		"due before opened":          {func(in *input) { in.dueAt = reviewOpenedAt.Add(-time.Second) }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := input{uuid.New(), uuid.New(), domain.ReviewModeMerchant, reviewScore, reviewDueAt}
			tc.change(&in)
			_, err := domain.NewReview(in.intentID, in.merchantID, in.mode, in.score, nil, reviewOpenedAt, in.dueAt)
			if tc.valid && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !tc.valid && !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

// REV1: who may still decide at each side of the deadline, and what is recorded.
func TestReview_Resolve(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		decision   domain.ReviewDecision
		note       string
		at         time.Time
		wantStatus domain.ReviewStatus
		wantNote   string
	}{
		"approve before due":            {domain.ReviewDecisionApprove, reviewNote, reviewDueAt.Add(-time.Nanosecond), domain.ReviewApproved, reviewNote},
		"approve without a note":        {domain.ReviewDecisionApprove, "", reviewOpenedAt, domain.ReviewApproved, ""},
		"approve with a blank note":     {domain.ReviewDecisionApprove, " \n ", reviewOpenedAt, domain.ReviewApproved, ""},
		"reject before due":             {domain.ReviewDecisionReject, reviewNote, reviewOpenedAt, domain.ReviewRejected, reviewNote},
		"reject at due":                 {domain.ReviewDecisionReject, reviewNote, reviewDueAt, domain.ReviewRejected, reviewNote},
		"reject after due":              {domain.ReviewDecisionReject, reviewNote, reviewDueAt.Add(time.Hour), domain.ReviewRejected, reviewNote},
		"note is trimmed":               {domain.ReviewDecisionReject, "  " + reviewNote + "\n", reviewOpenedAt, domain.ReviewRejected, reviewNote},
		"one-character note":            {domain.ReviewDecisionReject, "x", reviewOpenedAt, domain.ReviewRejected, "x"},
		"limit counts runes, not bytes": {domain.ReviewDecisionReject, strings.Repeat("é", reviewNoteLimit), reviewOpenedAt, domain.ReviewRejected, strings.Repeat("é", reviewNoteLimit)},
		"limit applies after trimming":  {domain.ReviewDecisionReject, " " + strings.Repeat("n", reviewNoteLimit) + " ", reviewOpenedAt, domain.ReviewRejected, strings.Repeat("n", reviewNoteLimit)},
		"line breaks are kept":          {domain.ReviewDecisionReject, "first\r\nsecond\tcolumn", reviewOpenedAt, domain.ReviewRejected, "first\nsecond\tcolumn"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			review := openReview(t)
			want := review
			resolvedBy, resolvedAt := reviewer, tc.at
			want.Status = tc.wantStatus
			want.Note = tc.wantNote
			want.ResolvedBy = &resolvedBy
			want.ResolvedAt = &resolvedAt

			if err := review.Resolve(tc.decision, reviewer, tc.note, tc.at); err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if !reflect.DeepEqual(review, want) {
				t.Fatalf("review = %+v, want %+v", review, want)
			}
		})
	}
}

// REV1: a refused resolution returns its typed error and changes nothing.
func TestReview_ResolveRefusedLeavesReviewUnchanged(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		decision domain.ReviewDecision
		by       actor.Actor
		note     string
		at       time.Time
		want     error
	}{
		"approve at due":             {domain.ReviewDecisionApprove, reviewer, reviewNote, reviewDueAt, domain.ErrReviewExpired},
		"approve after due":          {domain.ReviewDecisionApprove, reviewer, reviewNote, reviewDueAt.Add(time.Second), domain.ErrReviewExpired},
		"reject without a note":      {domain.ReviewDecisionReject, reviewer, "", reviewOpenedAt, domain.ErrValidation},
		"reject with a blank note":   {domain.ReviewDecisionReject, reviewer, " \t\n ", reviewOpenedAt, domain.ErrValidation},
		"reject with a long note":    {domain.ReviewDecisionReject, reviewer, strings.Repeat("n", reviewNoteLimit+1), reviewOpenedAt, domain.ErrValidation},
		"approve with a long note":   {domain.ReviewDecisionApprove, reviewer, strings.Repeat("n", reviewNoteLimit+1), reviewOpenedAt, domain.ErrValidation},
		"control character in note":  {domain.ReviewDecisionReject, reviewer, "bad\x00note", reviewOpenedAt, domain.ErrValidation},
		"lone carriage return":       {domain.ReviewDecisionReject, reviewer, "bad\rnote", reviewOpenedAt, domain.ErrValidation},
		"bidi override in note":      {domain.ReviewDecisionReject, reviewer, "bad\u202enote", reviewOpenedAt, domain.ErrValidation},
		"bidi isolate in note":       {domain.ReviewDecisionReject, reviewer, "bad\u2066note", reviewOpenedAt, domain.ErrValidation},
		"invalid UTF-8 in note":      {domain.ReviewDecisionReject, reviewer, "bad\xffnote", reviewOpenedAt, domain.ErrValidation},
		"unknown decision":           {"postpone", reviewer, reviewNote, reviewOpenedAt, domain.ErrValidation},
		"empty decision":             {"", reviewer, reviewNote, reviewOpenedAt, domain.ErrValidation},
		"no actor":                   {domain.ReviewDecisionApprove, actor.Actor{}, reviewNote, reviewOpenedAt, domain.ErrValidation},
		"actor without an id":        {domain.ReviewDecisionApprove, actor.Actor{Type: actor.TypeUser}, reviewNote, reviewOpenedAt, domain.ErrValidation},
		"actor with an unknown type": {domain.ReviewDecisionApprove, actor.Actor{Type: "robot", ID: "1"}, reviewNote, reviewOpenedAt, domain.ErrValidation},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			review := openReview(t)
			before := review
			err := review.Resolve(tc.decision, tc.by, tc.note, tc.at)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !reflect.DeepEqual(review, before) {
				t.Fatalf("review changed on error: %+v, want %+v", review, before)
			}
		})
	}
}

// REV1: a closed review keeps its first resolution, before and after the deadline.
func TestReview_ResolveOnlyOnce(t *testing.T) {
	t.Parallel()
	decisions := []domain.ReviewDecision{domain.ReviewDecisionApprove, domain.ReviewDecisionReject}
	for _, status := range []domain.ReviewStatus{domain.ReviewApproved, domain.ReviewRejected, domain.ReviewExpired} {
		for _, decision := range decisions {
			for when, at := range map[string]time.Time{"before due": reviewOpenedAt, "after due": reviewDueAt.Add(time.Hour)} {
				t.Run(string(status)+" then "+string(decision)+" "+when, func(t *testing.T) {
					t.Parallel()
					review := openReview(t)
					review.Status = status
					before := review
					if err := review.Resolve(decision, reviewer, reviewNote, at); !errors.Is(err, domain.ErrReviewAlreadyResolved) {
						t.Fatalf("err = %v, want ErrReviewAlreadyResolved", err)
					}
					if !reflect.DeepEqual(review, before) {
						t.Fatalf("review changed on error: %+v, want %+v", review, before)
					}
				})
			}
		}
	}
}

// The 400 answer echoes the error text, so it must not carry the note.
func TestReview_ResolveErrorDoesNotEchoNote(t *testing.T) {
	t.Parallel()
	review := openReview(t)
	err := review.Resolve(domain.ReviewDecisionReject, reviewer, reviewNote+"\x00", reviewOpenedAt)
	if err == nil || strings.Contains(err.Error(), reviewNote) {
		t.Fatalf("err = %v, want an error without the note", err)
	}
}
