package domain

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// ReviewStatus is the state of a Review.
type ReviewStatus string

// Statuses of a Review. Only an open review can be resolved. ReviewExpired has
// no transition yet: the review-timeout job of phase 12 adds it.
const (
	ReviewOpen     ReviewStatus = "open"
	ReviewApproved ReviewStatus = "approved"
	ReviewRejected ReviewStatus = "rejected"
	ReviewExpired  ReviewStatus = "expired"
)

// ReviewDecision is what a reviewer decides about a held payment.
type ReviewDecision string

// Review decisions.
const (
	ReviewDecisionApprove ReviewDecision = "approve"
	ReviewDecisionReject  ReviewDecision = "reject"
)

// Risk score range and note limit of a review.
const (
	minRiskScore       = 0
	maxRiskScore       = 100
	maxReviewNoteRunes = 500
)

// Review is the human decision on a payment the risk engine held. An intent has
// at most one, so the intent id identifies it.
type Review struct {
	PaymentIntentID uuid.UUID
	MerchantID      uuid.UUID
	// Mode is copied when the review opens: a later settings change does not
	// move the decision to someone else.
	Mode        ReviewMode
	Status      ReviewStatus
	RiskScore   float64
	RiskReasons []string
	Note        string
	// ResolvedBy and ResolvedAt are nil while the review is open.
	ResolvedBy *actor.Actor
	OpenedAt   time.Time
	DueAt      time.Time
	ResolvedAt *time.Time
}

// NewReview opens a review that must be approved before dueAt.
func NewReview(paymentIntentID, merchantID uuid.UUID, mode ReviewMode, riskScore float64, riskReasons []string, openedAt, dueAt time.Time) (Review, error) {
	if err := requireID("payment_intent_id", paymentIntentID); err != nil {
		return Review{}, err
	}
	if err := requireID("merchant_id", merchantID); err != nil {
		return Review{}, err
	}
	if !mode.Valid() {
		return Review{}, fmt.Errorf("%w: unknown review_mode %q", ErrValidation, mode)
	}
	if math.IsNaN(riskScore) || riskScore < minRiskScore || riskScore > maxRiskScore {
		return Review{}, fmt.Errorf("%w: risk_score out of range (%v)", ErrValidation, riskScore)
	}
	if !dueAt.After(openedAt) {
		return Review{}, fmt.Errorf("%w: due_at must be after opened_at", ErrValidation)
	}
	return Review{
		PaymentIntentID: paymentIntentID,
		MerchantID:      merchantID,
		Mode:            mode,
		Status:          ReviewOpen,
		RiskScore:       riskScore,
		RiskReasons:     slices.Clone(riskReasons),
		OpenedAt:        openedAt,
		DueAt:           dueAt,
	}, nil
}

// Resolve records the decision of by, once: a review that is no longer open
// yields ErrReviewAlreadyResolved. A rejection needs a note. An approval at or
// after DueAt yields ErrReviewExpired; a rejection is still accepted then,
// because it only releases the held money. On error the review is unchanged.
func (r *Review) Resolve(decision ReviewDecision, by actor.Actor, note string, now time.Time) error {
	var resolved ReviewStatus
	switch decision {
	case ReviewDecisionApprove:
		resolved = ReviewApproved
	case ReviewDecisionReject:
		resolved = ReviewRejected
	default:
		return fmt.Errorf("%w: unknown review decision %q", ErrValidation, decision)
	}
	if err := requireActor(by); err != nil {
		return err
	}
	text, err := normalizeFreeText("note", note, maxReviewNoteRunes)
	if err != nil {
		return err
	}
	if decision == ReviewDecisionReject && text == "" {
		return fmt.Errorf("%w: note required to reject", ErrValidation)
	}
	if r.Status != ReviewOpen {
		return fmt.Errorf("%w: status is %s", ErrReviewAlreadyResolved, r.Status)
	}
	if decision == ReviewDecisionApprove && !now.Before(r.DueAt) {
		return ErrReviewExpired
	}
	r.Status = resolved
	r.Note = text
	r.ResolvedBy = &by
	r.ResolvedAt = &now
	return nil
}
