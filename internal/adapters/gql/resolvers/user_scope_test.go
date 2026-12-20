package resolvers

import (
	"context"
	"testing"

	"github.com/javicabdev/asam-backend/internal/adapters/gql/model"
	"github.com/javicabdev/asam-backend/internal/domain/models"
	"github.com/javicabdev/asam-backend/internal/ports/input"
	"github.com/javicabdev/asam-backend/pkg/constants"
	appErrors "github.com/javicabdev/asam-backend/pkg/errors"
)

func ctxWithUser(role models.Role, memberID *uint) context.Context {
	return context.WithValue(context.Background(), constants.UserContextKey, &models.User{Role: role, MemberID: memberID})
}

func uintPtr(v uint) *uint { return &v }

// stubPaymentService records the filters ListPayments receives.
type stubPaymentService struct {
	input.PaymentService
	got input.PaymentFilters
}

func (s *stubPaymentService) ListPayments(_ context.Context, filters input.PaymentFilters) ([]*models.Payment, int, error) {
	s.got = filters
	return nil, 0, nil
}

// stubFamilyService answers GetByOriginMemberID and fails the test if the
// full list is requested.
type stubFamilyService struct {
	input.FamilyService
	t           *testing.T
	family      *models.Family
	err         error
	askedMember uint
}

func (s *stubFamilyService) GetByOriginMemberID(_ context.Context, memberID uint) (*models.Family, error) {
	s.askedMember = memberID
	return s.family, s.err
}

func (s *stubFamilyService) List(context.Context, int, int, *string, string) ([]*models.Family, int, error) {
	s.t.Fatal("a USER must not trigger a full family listing")
	return nil, 0, nil
}

func TestListPayments_ScopesUserToOwnMember(t *testing.T) {
	other := "2"
	tests := []struct {
		name   string
		ctx    context.Context
		filter *model.PaymentFilter
		want   *uint
	}{
		{name: "user without filter", ctx: ctxWithUser(models.RoleUser, uintPtr(1)), filter: nil, want: uintPtr(1)},
		{name: "user asking for own member", ctx: ctxWithUser(models.RoleUser, uintPtr(1)), filter: &model.PaymentFilter{MemberID: strPtr("1")}, want: uintPtr(1)},
		{name: "user asking for another member", ctx: ctxWithUser(models.RoleUser, uintPtr(1)), filter: &model.PaymentFilter{MemberID: &other}, want: uintPtr(1)},
		{name: "admin without filter", ctx: ctxWithUser(models.RoleAdmin, nil), filter: nil, want: nil},
		{name: "admin filtering by member", ctx: ctxWithUser(models.RoleAdmin, nil), filter: &model.PaymentFilter{MemberID: &other}, want: uintPtr(2)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &stubPaymentService{}
			r := &queryResolver{&Resolver{paymentService: svc}}

			if _, err := r.ListPayments(tt.ctx, tt.filter); err != nil {
				t.Fatalf("ListPayments() error = %v", err)
			}

			switch {
			case tt.want == nil && svc.got.MemberID != nil:
				t.Fatalf("MemberID = %d, want no member filter", *svc.got.MemberID)
			case tt.want != nil && (svc.got.MemberID == nil || *svc.got.MemberID != *tt.want):
				t.Fatalf("MemberID = %v, want %d", svc.got.MemberID, *tt.want)
			}
		})
	}
}

func TestListPayments_RequiresAuthenticatedUser(t *testing.T) {
	r := &queryResolver{&Resolver{paymentService: &stubPaymentService{}}}

	if _, err := r.ListPayments(context.Background(), nil); err == nil {
		t.Fatal("ListPayments() without a user must fail")
	}
}

func TestListFamilies_UserGetsOnlyOwnFamily(t *testing.T) {
	origin := uint(7)
	tests := []struct {
		name      string
		family    *models.Family
		err       error
		wantCount int
		wantErr   bool
	}{
		{name: "origin member of a family", family: &models.Family{MiembroOrigenID: &origin}, wantCount: 1},
		{name: "individual member without family", err: appErrors.NotFound("family", nil), wantCount: 0},
		{name: "lookup failure is reported", err: appErrors.DB(context.DeadlineExceeded, "db down"), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &stubFamilyService{t: t, family: tt.family, err: tt.err}
			r := &queryResolver{&Resolver{familyService: svc}}

			conn, err := r.ListFamilies(ctxWithUser(models.RoleUser, &origin), nil)
			if tt.wantErr {
				if err == nil {
					t.Fatal("ListFamilies() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("ListFamilies() error = %v", err)
			}
			if svc.askedMember != origin {
				t.Fatalf("looked up member %d, want %d", svc.askedMember, origin)
			}
			if len(conn.Nodes) != tt.wantCount || conn.PageInfo.TotalCount != tt.wantCount {
				t.Fatalf("got %d nodes (total %d), want %d", len(conn.Nodes), conn.PageInfo.TotalCount, tt.wantCount)
			}
			if conn.Nodes == nil {
				t.Fatal("Nodes must be an empty list, not null")
			}
		})
	}
}

func strPtr(s string) *string { return &s }
