package middleware

import (
	"context"
	"testing"

	"github.com/javicabdev/asam-backend/internal/domain/models"
	"github.com/javicabdev/asam-backend/pkg/constants"
)

func ctxWithUser(role models.Role, memberID *uint) context.Context {
	return context.WithValue(context.Background(), constants.UserContextKey, &models.User{Role: role, MemberID: memberID})
}

func TestCanAccessFamily(t *testing.T) {
	own, other := uint(7), uint(8)

	tests := []struct {
		name     string
		ctx      context.Context
		originID *uint
		wantErr  bool
	}{
		{name: "admin reads any family", ctx: ctxWithUser(models.RoleAdmin, nil), originID: &other},
		{name: "admin reads a family without origin member", ctx: ctxWithUser(models.RoleAdmin, nil), originID: nil},
		{name: "user reads their own family", ctx: ctxWithUser(models.RoleUser, &own), originID: &own},
		{name: "user cannot read another family", ctx: ctxWithUser(models.RoleUser, &own), originID: &other, wantErr: true},
		{name: "user cannot read a family without origin member", ctx: ctxWithUser(models.RoleUser, &own), originID: nil, wantErr: true},
		{name: "anonymous cannot read a family without origin member", ctx: context.Background(), originID: nil, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CanAccessFamily(tt.ctx, tt.originID)
			if (err != nil) != tt.wantErr {
				t.Errorf("CanAccessFamily() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
