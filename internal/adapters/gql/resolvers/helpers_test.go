package resolvers

import (
	"testing"

	"github.com/javicabdev/asam-backend/internal/adapters/gql/model"
)

func TestOrderByClause(t *testing.T) {
	tests := []struct {
		name string
		sort *model.SortInput
		want string
	}{
		{name: "no sort", sort: nil, want: ""},
		{name: "known field", sort: &model.SortInput{Field: "numero_socio", Direction: model.SortDirectionAsc}, want: "membership_number ASC"},
		{name: "descending", sort: &model.SortInput{Field: "estado", Direction: model.SortDirectionDesc}, want: "state DESC"},
		{name: "enum spelling", sort: &model.SortInput{Field: "FECHA_ALTA", Direction: model.SortDirectionAsc}, want: "registration_date ASC"},
		{name: "column name sent by the frontend", sort: &model.SortInput{Field: "membership_type", Direction: model.SortDirectionDesc}, want: "membership_type DESC"},
		{name: "frontend state column", sort: &model.SortInput{Field: "state", Direction: model.SortDirectionAsc}, want: "state ASC"},
		{name: "unknown field", sort: &model.SortInput{Field: "password", Direction: model.SortDirectionAsc}, want: ""},
		{
			name: "injected expression",
			sort: &model.SortInput{Field: "numero_socio ,(SELECT password FROM users LIMIT 1)", Direction: model.SortDirectionAsc},
			want: "",
		},
		{name: "invalid direction falls back to ascending", sort: &model.SortInput{Field: "nombre", Direction: "DESC; DROP TABLE members"}, want: "name ASC"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := orderByClause(memberSortColumns, tt.sort); got != tt.want {
				t.Errorf("orderByClause() = %q, want %q", got, tt.want)
			}
		})
	}
}
