package domain_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestNewMembership(t *testing.T) {
	t.Parallel()

	merchantID, userID := uuid.New(), uuid.New()
	tests := []struct {
		name       string
		merchantID uuid.UUID
		userID     uuid.UUID
		role       domain.Role
		wantErr    bool
	}{
		{name: "owner", merchantID: merchantID, userID: userID, role: domain.RoleOwner},
		{name: "risk analyst", merchantID: merchantID, userID: userID, role: domain.RoleRiskAnalyst},
		{name: "unknown role", merchantID: merchantID, userID: userID, role: "superuser", wantErr: true},
		{name: "empty role", merchantID: merchantID, userID: userID, role: "", wantErr: true},
		{name: "no merchant", merchantID: uuid.Nil, userID: userID, role: domain.RoleViewer, wantErr: true},
		{name: "no user", merchantID: merchantID, userID: uuid.Nil, role: domain.RoleViewer, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, err := domain.NewMembership(tt.merchantID, tt.userID, tt.role, fixtureNow)
			if tt.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewMembership err = %v", err)
			}
			if m.MerchantID != tt.merchantID || m.UserID != tt.userID || m.Role != tt.role ||
				m.Status != domain.MembershipActive || !m.CreatedAt.Equal(fixtureNow) {
				t.Errorf("membership = %+v", m)
			}
		})
	}
}

// assignableRoles are the roles ChangeRole and Reactivate may set.
func assignableRoles() []domain.Role {
	return []domain.Role{
		domain.RoleAdmin,
		domain.RoleDeveloper,
		domain.RoleOperations,
		domain.RoleRiskAnalyst,
		domain.RoleViewer,
	}
}

func membershipWith(role domain.Role, status domain.MembershipStatus) domain.Membership {
	return domain.Membership{
		MerchantID: uuid.New(),
		UserID:     uuid.New(),
		Role:       role,
		Status:     status,
		CreatedAt:  fixtureNow,
	}
}

func TestMembership_ChangeRole_Allowed(t *testing.T) {
	t.Parallel()

	for _, from := range assignableRoles() {
		for _, to := range assignableRoles() {
			t.Run(string(from)+" to "+string(to), func(t *testing.T) {
				t.Parallel()
				m := membershipWith(from, domain.MembershipActive)
				if err := m.ChangeRole(to, fixtureNow); err != nil {
					t.Fatalf("ChangeRole err = %v", err)
				}
				if err := m.ChangeRole(to, fixtureNow.Add(time.Minute)); err != nil {
					t.Fatalf("repeat ChangeRole err = %v", err)
				}
				if m.Role != to || m.Status != domain.MembershipActive || !m.CreatedAt.Equal(fixtureNow) {
					t.Fatalf("membership = %+v, want role %s active", m, to)
				}
			})
		}
	}
}

func TestMembership_ChangeRole_Refused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		status   domain.MembershipStatus
		from, to domain.Role
		now      time.Time
		want     []error
		notWant  []error
	}{
		{
			name: "owner target", status: domain.MembershipActive, from: domain.RoleAdmin, to: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrCannotAssignOwner, domain.ErrValidation},
			notWant: []error{domain.ErrCannotChangeOwner, domain.ErrInvalidStatusTransition},
		},
		{
			name: "unknown role", status: domain.MembershipActive, from: domain.RoleAdmin, to: "superuser", now: fixtureNow,
			want:    []error{domain.ErrValidation},
			notWant: []error{domain.ErrCannotAssignOwner, domain.ErrCannotChangeOwner},
		},
		{
			name: "empty role", status: domain.MembershipActive, from: domain.RoleViewer, to: "", now: fixtureNow,
			want:    []error{domain.ErrValidation},
			notWant: []error{domain.ErrCannotAssignOwner},
		},
		{
			name: "owner row to admin", status: domain.MembershipActive, from: domain.RoleOwner, to: domain.RoleAdmin, now: fixtureNow,
			want:    []error{domain.ErrCannotChangeOwner},
			notWant: []error{domain.ErrValidation, domain.ErrInvalidStatusTransition, domain.ErrCannotAssignOwner},
		},
		{
			name: "owner row to owner", status: domain.MembershipActive, from: domain.RoleOwner, to: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrCannotChangeOwner},
			notWant: []error{domain.ErrCannotAssignOwner, domain.ErrValidation},
		},
		{
			name: "owner row to unknown role", status: domain.MembershipActive, from: domain.RoleOwner, to: "superuser", now: fixtureNow,
			want:    []error{domain.ErrCannotChangeOwner},
			notWant: []error{domain.ErrValidation},
		},
		{
			name: "removed owner", status: domain.MembershipRemoved, from: domain.RoleOwner, to: domain.RoleViewer, now: fixtureNow,
			want:    []error{domain.ErrCannotChangeOwner},
			notWant: []error{domain.ErrInvalidStatusTransition},
		},
		{
			name: "removed member", status: domain.MembershipRemoved, from: domain.RoleAdmin, to: domain.RoleViewer, now: fixtureNow,
			want:    []error{domain.ErrInvalidStatusTransition},
			notWant: []error{domain.ErrValidation, domain.ErrCannotChangeOwner},
		},
		{
			name: "removed member to owner", status: domain.MembershipRemoved, from: domain.RoleDeveloper, to: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrInvalidStatusTransition},
			notWant: []error{domain.ErrCannotAssignOwner},
		},
		{
			name: "empty status", status: "", from: domain.RoleOperations, to: domain.RoleViewer, now: fixtureNow,
			want: []error{domain.ErrInvalidStatusTransition},
		},
		{
			name: "zero time", status: domain.MembershipActive, from: domain.RoleRiskAnalyst, to: domain.RoleViewer, now: time.Time{},
			want:    []error{domain.ErrValidation},
			notWant: []error{domain.ErrCannotAssignOwner, domain.ErrInvalidStatusTransition},
		},
		{
			name: "owner row with zero time", status: domain.MembershipActive, from: domain.RoleOwner, to: domain.RoleAdmin, now: time.Time{},
			want:    []error{domain.ErrCannotChangeOwner},
			notWant: []error{domain.ErrValidation},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := membershipWith(tt.from, tt.status)
			before := m
			err := m.ChangeRole(tt.to, tt.now)
			assertTransitionErr(t, err, tt.want, tt.notWant)
			if !reflect.DeepEqual(m, before) {
				t.Fatalf("membership changed on failure:\n  %+v\nwas\n  %+v", m, before)
			}
		})
	}
}

func TestMembership_ChangeRole_RefusesOwnerTargetFromEveryRole(t *testing.T) {
	t.Parallel()

	for _, from := range assignableRoles() {
		t.Run(string(from), func(t *testing.T) {
			t.Parallel()
			m := membershipWith(from, domain.MembershipActive)
			before := m
			err := m.ChangeRole(domain.RoleOwner, fixtureNow)
			if !errors.Is(err, domain.ErrCannotAssignOwner) || !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrCannotAssignOwner and ErrValidation", err)
			}
			if reflect.DeepEqual(m, before) {
				return
			}
			t.Fatalf("membership changed on failure: %+v", m)
		})
	}
}

func TestMembership_Remove(t *testing.T) {
	t.Parallel()

	t.Run("allowed", func(t *testing.T) {
		t.Parallel()
		for _, role := range assignableRoles() {
			t.Run(string(role), func(t *testing.T) {
				t.Parallel()
				m := membershipWith(role, domain.MembershipActive)
				if err := m.Remove(fixtureNow); err != nil {
					t.Fatalf("Remove err = %v", err)
				}
				if m.Status != domain.MembershipRemoved || m.Role != role || !m.CreatedAt.Equal(fixtureNow) {
					t.Fatalf("membership = %+v, want removed %s", m, role)
				}
				before := m
				err := m.Remove(fixtureNow.Add(time.Minute))
				if !errors.Is(err, domain.ErrInvalidStatusTransition) {
					t.Fatalf("repeat Remove err = %v, want ErrInvalidStatusTransition", err)
				}
				if !reflect.DeepEqual(m, before) {
					t.Fatalf("repeat Remove changed membership: %+v", m)
				}
			})
		}
	})

	refused := []struct {
		name    string
		status  domain.MembershipStatus
		role    domain.Role
		now     time.Time
		want    []error
		notWant []error
	}{
		{
			name: "active owner", status: domain.MembershipActive, role: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrCannotRemoveOwner},
			notWant: []error{domain.ErrInvalidStatusTransition, domain.ErrValidation},
		},
		{
			name: "removed owner", status: domain.MembershipRemoved, role: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrCannotRemoveOwner},
			notWant: []error{domain.ErrInvalidStatusTransition},
		},
		{
			name: "owner with zero time", status: domain.MembershipActive, role: domain.RoleOwner, now: time.Time{},
			want:    []error{domain.ErrCannotRemoveOwner},
			notWant: []error{domain.ErrValidation},
		},
		{
			name: "already removed", status: domain.MembershipRemoved, role: domain.RoleAdmin, now: fixtureNow,
			want: []error{domain.ErrInvalidStatusTransition},
		},
		{
			name: "empty status", status: "", role: domain.RoleViewer, now: fixtureNow,
			want: []error{domain.ErrInvalidStatusTransition},
		},
		{
			name: "zero time", status: domain.MembershipActive, role: domain.RoleDeveloper, now: time.Time{},
			want:    []error{domain.ErrValidation},
			notWant: []error{domain.ErrInvalidStatusTransition, domain.ErrCannotRemoveOwner},
		},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := membershipWith(tt.role, tt.status)
			before := m
			err := m.Remove(tt.now)
			assertTransitionErr(t, err, tt.want, tt.notWant)
			if !reflect.DeepEqual(m, before) {
				t.Fatalf("membership changed on failure:\n  %+v\nwas\n  %+v", m, before)
			}
			if err = m.Remove(tt.now); err == nil {
				t.Fatal("repeat Remove err = nil")
			}
			assertTransitionErr(t, err, tt.want, tt.notWant)
			if !reflect.DeepEqual(m, before) {
				t.Fatalf("repeat Remove changed membership: %+v", m)
			}
		})
	}
}

func TestMembership_Reactivate(t *testing.T) {
	t.Parallel()

	previous := append(assignableRoles(), domain.RoleOwner)
	t.Run("allowed", func(t *testing.T) {
		t.Parallel()
		for _, from := range previous {
			for _, to := range assignableRoles() {
				t.Run(string(from)+" to "+string(to), func(t *testing.T) {
					t.Parallel()
					m := membershipWith(from, domain.MembershipRemoved)
					if err := m.Reactivate(to, fixtureNow); err != nil {
						t.Fatalf("Reactivate err = %v", err)
					}
					if m.Role != to || m.Status != domain.MembershipActive || !m.CreatedAt.Equal(fixtureNow) {
						t.Fatalf("membership = %+v, want role %s active", m, to)
					}
					before := m
					err := m.Reactivate(to, fixtureNow.Add(time.Minute))
					if !errors.Is(err, domain.ErrInvalidStatusTransition) || errors.Is(err, domain.ErrCannotAssignOwner) {
						t.Fatalf("repeat Reactivate err = %v, want ErrInvalidStatusTransition", err)
					}
					if !reflect.DeepEqual(m, before) {
						t.Fatalf("repeat Reactivate changed membership: %+v", m)
					}
				})
			}
		}
	})

	refused := []struct {
		name     string
		status   domain.MembershipStatus
		from, to domain.Role
		now      time.Time
		want     []error
		notWant  []error
	}{
		{
			name: "owner target", status: domain.MembershipRemoved, from: domain.RoleAdmin, to: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrCannotAssignOwner, domain.ErrValidation},
			notWant: []error{domain.ErrInvalidStatusTransition, domain.ErrCannotChangeOwner},
		},
		{
			name: "removed owner to owner", status: domain.MembershipRemoved, from: domain.RoleOwner, to: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrCannotAssignOwner, domain.ErrValidation},
			notWant: []error{domain.ErrInvalidStatusTransition, domain.ErrCannotChangeOwner},
		},
		{
			name: "unknown role", status: domain.MembershipRemoved, from: domain.RoleViewer, to: "superuser", now: fixtureNow,
			want:    []error{domain.ErrValidation},
			notWant: []error{domain.ErrCannotAssignOwner},
		},
		{
			name: "empty role", status: domain.MembershipRemoved, from: domain.RoleOperations, to: "", now: fixtureNow,
			want:    []error{domain.ErrValidation},
			notWant: []error{domain.ErrCannotAssignOwner},
		},
		{
			name: "zero time", status: domain.MembershipRemoved, from: domain.RoleDeveloper, to: domain.RoleAdmin, now: time.Time{},
			want:    []error{domain.ErrValidation},
			notWant: []error{domain.ErrCannotAssignOwner, domain.ErrInvalidStatusTransition},
		},
		{
			name: "active member", status: domain.MembershipActive, from: domain.RoleAdmin, to: domain.RoleViewer, now: fixtureNow,
			want:    []error{domain.ErrInvalidStatusTransition},
			notWant: []error{domain.ErrValidation, domain.ErrCannotAssignOwner},
		},
		{
			name: "active owner", status: domain.MembershipActive, from: domain.RoleOwner, to: domain.RoleAdmin, now: fixtureNow,
			want:    []error{domain.ErrInvalidStatusTransition},
			notWant: []error{domain.ErrCannotChangeOwner, domain.ErrCannotRemoveOwner},
		},
		{
			name: "active to owner", status: domain.MembershipActive, from: domain.RoleViewer, to: domain.RoleOwner, now: fixtureNow,
			want:    []error{domain.ErrInvalidStatusTransition},
			notWant: []error{domain.ErrCannotAssignOwner},
		},
		{
			name: "empty status", status: "", from: domain.RoleRiskAnalyst, to: domain.RoleViewer, now: fixtureNow,
			want: []error{domain.ErrInvalidStatusTransition},
		},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := membershipWith(tt.from, tt.status)
			before := m
			err := m.Reactivate(tt.to, tt.now)
			assertTransitionErr(t, err, tt.want, tt.notWant)
			if !reflect.DeepEqual(m, before) {
				t.Fatalf("membership changed on failure:\n  %+v\nwas\n  %+v", m, before)
			}
		})
	}
}

// TestMembership_RepeatTransitions walks one row through the transitions a
// member can take, including the call that repeats each one.
func TestMembership_RepeatTransitions(t *testing.T) {
	t.Parallel()

	m, err := domain.NewMembership(uuid.New(), uuid.New(), domain.RoleAdmin, fixtureNow)
	if err != nil {
		t.Fatalf("NewMembership err = %v", err)
	}
	if err := m.ChangeRole(domain.RoleDeveloper, fixtureNow); err != nil {
		t.Fatalf("ChangeRole err = %v", err)
	}
	if err := m.ChangeRole(domain.RoleDeveloper, fixtureNow); err != nil {
		t.Fatalf("repeat ChangeRole err = %v", err)
	}
	if err := m.Remove(fixtureNow); err != nil {
		t.Fatalf("Remove err = %v", err)
	}
	if err := m.Remove(fixtureNow); !errors.Is(err, domain.ErrInvalidStatusTransition) || m.Status != domain.MembershipRemoved || m.Role != domain.RoleDeveloper {
		t.Fatalf("repeat Remove err = %v, membership = %+v", err, m)
	}
	if err := m.ChangeRole(domain.RoleViewer, fixtureNow); !errors.Is(err, domain.ErrInvalidStatusTransition) || m.Role != domain.RoleDeveloper {
		t.Fatalf("ChangeRole on removed err = %v, membership = %+v", err, m)
	}
	if err := m.Reactivate(domain.RoleOwner, fixtureNow); !errors.Is(err, domain.ErrCannotAssignOwner) || m.Status != domain.MembershipRemoved {
		t.Fatalf("Reactivate owner err = %v, membership = %+v", err, m)
	}
	if err := m.Reactivate(domain.RoleViewer, fixtureNow); err != nil {
		t.Fatalf("Reactivate err = %v", err)
	}
	if m.Status != domain.MembershipActive || m.Role != domain.RoleViewer {
		t.Fatalf("membership = %+v, want active viewer", m)
	}
	if err := m.Reactivate(domain.RoleAdmin, fixtureNow); !errors.Is(err, domain.ErrInvalidStatusTransition) || m.Role != domain.RoleViewer {
		t.Fatalf("repeat Reactivate err = %v, membership = %+v", err, m)
	}
	if err := m.ChangeRole(domain.RoleOperations, fixtureNow); err != nil {
		t.Fatalf("ChangeRole after reactivate err = %v", err)
	}
	if m.Role != domain.RoleOperations || m.Status != domain.MembershipActive || !m.CreatedAt.Equal(fixtureNow) {
		t.Fatalf("membership = %+v", m)
	}
}

func TestTransferOwnership(t *testing.T) {
	t.Parallel()

	ownerID, memberID, otherID := uuid.New(), uuid.New(), uuid.New()
	owner := domain.Membership{MerchantID: uuid.New(), UserID: ownerID, Role: domain.RoleOwner, Status: domain.MembershipActive, CreatedAt: fixtureNow}
	member := domain.Membership{MerchantID: owner.MerchantID, UserID: memberID, Role: domain.RoleDeveloper, Status: domain.MembershipActive, CreatedAt: fixtureNow}
	removed := domain.Membership{MerchantID: owner.MerchantID, UserID: otherID, Role: domain.RoleAdmin, Status: domain.MembershipRemoved, CreatedAt: fixtureNow}
	rows := []domain.Membership{member, owner, removed}

	t.Run("demotes then promotes", func(t *testing.T) {
		t.Parallel()
		before := append([]domain.Membership(nil), rows...)
		demoted, promoted, err := domain.TransferOwnership(rows, ownerID, memberID, fixtureNow)
		if err != nil {
			t.Fatalf("TransferOwnership: %v", err)
		}
		if demoted.UserID != ownerID || demoted.Role != domain.RoleAdmin || demoted.Status != domain.MembershipActive {
			t.Fatalf("demoted = %+v", demoted)
		}
		if promoted.UserID != memberID || promoted.Role != domain.RoleOwner || promoted.Status != domain.MembershipActive {
			t.Fatalf("promoted = %+v", promoted)
		}
		if !reflect.DeepEqual(rows, before) {
			t.Fatalf("input changed: %+v", rows)
		}
	})

	t.Run("already owner", func(t *testing.T) {
		t.Parallel()
		previous, current, err := domain.TransferOwnership(rows, ownerID, ownerID, fixtureNow)
		if err != nil {
			t.Fatalf("TransferOwnership: %v", err)
		}
		if previous != owner || current != owner {
			t.Fatalf("previous = %+v current = %+v, want the owner twice", previous, current)
		}
	})

	refused := []struct {
		name        string
		memberships []domain.Membership
		expected    uuid.UUID
		target      uuid.UUID
		now         time.Time
		want        []error
		notWant     []error
	}{
		{
			name: "stale owner", memberships: rows, expected: memberID, target: otherID, now: fixtureNow,
			want: []error{domain.ErrOwnerMismatch}, notWant: []error{domain.ErrValidation, domain.ErrCannotChangeOwner},
		},
		{
			name: "no owner", memberships: []domain.Membership{member}, expected: memberID, target: memberID, now: fixtureNow,
			want: []error{domain.ErrOwnerMismatch},
		},
		{
			name: "two owners",
			memberships: []domain.Membership{
				owner,
				{MerchantID: owner.MerchantID, UserID: memberID, Role: domain.RoleOwner, Status: domain.MembershipActive, CreatedAt: fixtureNow},
			},
			expected: ownerID, target: otherID, now: fixtureNow,
			want: []error{domain.ErrMerchantOwnerExists}, notWant: []error{domain.ErrOwnerMismatch},
		},
		{
			name: "missing target", memberships: rows, expected: ownerID, target: uuid.New(), now: fixtureNow,
			want: []error{domain.ErrMembershipNotFound},
		},
		{
			name: "removed target", memberships: rows, expected: ownerID, target: otherID, now: fixtureNow,
			want: []error{domain.ErrInvalidStatusTransition}, notWant: []error{domain.ErrOwnerMismatch, domain.ErrCannotAssignOwner},
		},
		{
			name: "zero time", memberships: rows, expected: ownerID, target: memberID,
			want: []error{domain.ErrValidation}, notWant: []error{domain.ErrOwnerMismatch},
		},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			before := append([]domain.Membership(nil), tt.memberships...)
			_, _, err := domain.TransferOwnership(tt.memberships, tt.expected, tt.target, tt.now)
			assertTransitionErr(t, err, tt.want, tt.notWant)
			if !reflect.DeepEqual(tt.memberships, before) {
				t.Fatalf("input changed: %+v", tt.memberships)
			}
		})
	}
}

func assertTransitionErr(t *testing.T, err error, want, notWant []error) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil, want an error")
	}
	for _, target := range want {
		if !errors.Is(err, target) {
			t.Errorf("err = %v, want errors.Is %v", err, target)
		}
	}
	for _, target := range notWant {
		if errors.Is(err, target) {
			t.Errorf("err = %v, want no errors.Is %v", err, target)
		}
	}
}
