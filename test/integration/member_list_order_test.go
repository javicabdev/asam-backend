package integration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javicabdev/asam-backend/internal/domain/models"
	"github.com/javicabdev/asam-backend/internal/ports/output"
)

// TestMemberListOrderBy runs the member list with every ORDER BY column the
// API accepts. The columns are named in two allowlists (the GraphQL resolver's
// and the member service's) that only a real database can check: a name that
// is not a column of members is a SQL error, not a compile error.
func TestMemberListOrderBy(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := setupMemberRepository(database)

	day := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	left := day.AddDate(2, 0, 0)
	require.NoError(t, repo.Create(ctx, &models.Member{
		MembershipNumber: "B90001", MembershipType: models.TipoMembresiaPIndividual, Name: "Ana", Surnames: "Zeta",
		Address: "A", Postcode: "08001", City: "Barcelona", State: models.EstadoActivo, RegistrationDate: day,
	}))
	require.NoError(t, repo.Create(ctx, &models.Member{
		MembershipNumber: "A90002", MembershipType: models.TipoMembresiaPFamiliar, Name: "Bea", Surnames: "Alfa",
		Address: "A", Postcode: "08001", City: "Girona", State: models.EstadoInactivo, RegistrationDate: day.AddDate(1, 0, 0), LeavingDate: &left,
	}))

	numbers := func(orderBy string) []string {
		t.Helper()
		members, total, err := repo.List(ctx, output.MemberFilters{OrderBy: orderBy, Page: 1, PageSize: 10})
		require.NoError(t, err, "ORDER BY %s", orderBy)
		require.Equal(t, 2, total)
		out := make([]string, len(members))
		for i, m := range members {
			out[i] = m.MembershipNumber
		}
		return out
	}

	columns := []string{
		"membership_number", "name", "surnames", "membership_type", "state",
		"city", "province", "registration_date", "leaving_date",
	}
	for _, column := range columns {
		numbers(column + " ASC")
		numbers(column + " DESC")
	}

	// "individual" > "familiar" and "inactive" > "active" alphabetically.
	assert.Equal(t, []string{"A90002", "B90001"}, numbers("membership_type ASC"))
	assert.Equal(t, []string{"B90001", "A90002"}, numbers("membership_type DESC"))
	assert.Equal(t, []string{"B90001", "A90002"}, numbers("state ASC"))
	assert.Equal(t, []string{"A90002", "B90001"}, numbers("membership_number ASC"))
	assert.Equal(t, []string{"B90001", "A90002"}, numbers("registration_date ASC"))
}
