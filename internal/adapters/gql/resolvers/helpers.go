package resolvers

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/javicabdev/asam-backend/internal/adapters/gql/model"
	"github.com/javicabdev/asam-backend/internal/domain/models"
	"github.com/javicabdev/asam-backend/internal/ports/input"
)

// API field names, shared by sort keys and validation error details.
const (
	fieldAmount = "amount"
	fieldStatus = "status"

	// fieldNumeroSocio is the sort field for the member number, shared by
	// members and families.
	fieldNumeroSocio = "numero_socio"
)

// paymentSortFieldMap mapea los nombres de campo del frontend a las columnas de BD
var paymentSortFieldMap = map[string]string{
	"memberNumber":      "Member__membership_number", // Preload alias
	"memberName":        "Member__name",              // Ordenar por nombre
	fieldAmount:         "payments.amount",
	"membershipFeeYear": "MembershipFee__year", // Preload alias
	"paymentDate":       "payments.payment_date",
	"paymentMethod":     "payments.payment_method",
	fieldStatus:         "payments.status",
}

// memberSortColumns maps the sort fields a client may send for members to
// their database columns. The frontend sends the column names themselves
// (membership_number, state...); the Spanish API field names are accepted too.
var memberSortColumns = sortColumns(
	[]string{
		"membership_number", "name", "surnames", "membership_type", "state",
		"city", "province", "registration_date", "leaving_date",
	},
	map[string]string{
		fieldNumeroSocio: "membership_number",
		"nombre":         "name",
		"apellidos":      "surnames",
		"tipo_membresia": "membership_type",
		"estado":         "state",
		"poblacion":      "city",
		"provincia":      "province",
		"fecha_alta":     "registration_date",
		"fecha_baja":     "leaving_date",
	},
)

// sortColumns builds a sort allowlist: every column is accepted under its own
// name, and each alias under the column it stands for.
func sortColumns(columns []string, aliases map[string]string) map[string]string {
	allowed := make(map[string]string, len(columns)+len(aliases))
	for _, column := range columns {
		allowed[column] = column
	}
	for alias, column := range aliases {
		allowed[alias] = column
	}
	return allowed
}

// familySortColumns maps the sort fields a client may send for families to
// their database columns.
var familySortColumns = map[string]string{
	fieldNumeroSocio:   fieldNumeroSocio,
	"esposo_nombre":    "esposo_nombre",
	"esposo_apellidos": "esposo_apellidos",
	"esposa_nombre":    "esposa_nombre",
	"esposa_apellidos": "esposa_apellidos",
}

// orderByClause builds an ORDER BY clause from a client sort input. The field
// is free text in the schema, so it is only ever used as a key into columns:
// nothing the client sends reaches the SQL. An unknown field means no explicit
// order.
func orderByClause(columns map[string]string, sort *model.SortInput) string {
	if sort == nil {
		return ""
	}
	column, ok := columns[strings.ToLower(sort.Field)]
	if !ok {
		return ""
	}
	if sort.Direction == model.SortDirectionDesc {
		return column + " DESC"
	}
	return column + " ASC"
}

// parseID convierte un ID de string a uint
func parseID(id string) (uint, error) {
	parsed, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return 0, err
	}
	return uint(parsed), nil
}

// stringPtr creates a pointer to a string
func stringPtr(s string) *string {
	return &s
}

// containsIgnoreCase verifica si s contiene substr sin importar mayúsculas/minúsculas
func containsIgnoreCase(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

// mapMemberFilterToDomain convierte un filtro GraphQL a un filtro del dominio
func (r *queryResolver) mapMemberFilterToDomain(filter *model.MemberFilter) input.MemberFilters {
	// Define default values
	page := 1
	pageSize := 10
	var estado *string
	var tipoMembresia *string
	var searchTerm *string
	var orderBy string

	if filter != nil {
		// Extract pagination
		if filter.Pagination != nil {
			page = filter.Pagination.Page
			pageSize = filter.Pagination.PageSize
		}
		// Map State (ACTIVE / INACTIVE) → (activo / inactivo)
		if filter.Estado != nil {
			tmp := ""
			switch *filter.Estado {
			case model.MemberStatusActive:
				tmp = models.EstadoActivo
			case model.MemberStatusInactive:
				tmp = models.EstadoInactivo
			}
			estado = &tmp
		}
		// Map membership type (INDIVIDUAL / FAMILY) → (individual / familiar)
		if filter.TipoMembresia != nil {
			tmp := ""
			switch *filter.TipoMembresia {
			case model.MembershipTypeIndividual:
				tmp = models.TipoMembresiaPIndividual
			case model.MembershipTypeFamily:
				tmp = models.TipoMembresiaPFamiliar
			}
			tipoMembresia = &tmp
		}
		// Extract search term
		if filter.SearchTerm != nil {
			searchTerm = filter.SearchTerm
		}
		// Extract sort
		orderBy = orderByClause(memberSortColumns, filter.Sort)
	}

	return input.MemberFilters{
		State:          estado,
		MembershipType: tipoMembresia,
		SearchTerm:     searchTerm,
		Page:           page,
		PageSize:       pageSize,
		OrderBy:        orderBy,
	}
}

// buildMemberConnection construye una respuesta de conexión para miembros
func (r *queryResolver) buildMemberConnection(members []*models.Member, totalCount int, page int, pageSize int) *model.MemberConnection {
	// Convert slice to pointer slice if needed
	memberPtrs := make([]*models.Member, len(members))
	for i, m := range members {
		// Create a copy to avoid pointer issues
		copy := *m
		memberPtrs[i] = &copy
	}

	// Calculate pagination info
	totalPages := (totalCount + pageSize - 1) / pageSize
	hasNextPage := page < totalPages
	hasPreviousPage := page > 1

	// Build PageInfo
	pageInfo := &model.PageInfo{
		HasNextPage:     hasNextPage,
		HasPreviousPage: hasPreviousPage,
		TotalCount:      totalCount,
	}

	return &model.MemberConnection{
		Nodes:    memberPtrs,
		PageInfo: pageInfo,
	}
}

// buildUserConnection builds a UserConnection response from users and pagination info
func (r *queryResolver) buildUserConnection(users []*models.User, totalCount int64, page int, pageSize int) *model.UserConnection {
	// Calculate pagination info
	totalPages := int((totalCount + int64(pageSize) - 1) / int64(pageSize))
	hasNextPage := page < totalPages
	hasPreviousPage := page > 1

	// Build PageInfo
	pageInfo := &model.PageInfo{
		HasNextPage:     hasNextPage,
		HasPreviousPage: hasPreviousPage,
		TotalCount:      int(totalCount),
	}

	return &model.UserConnection{
		Nodes:    users,
		PageInfo: pageInfo,
	}
}

// buildPaymentConnection builds a PaymentConnection response from payments and pagination info
func (r *queryResolver) buildPaymentConnection(payments []*models.Payment, totalCount int, page int, pageSize int) *model.PaymentConnection {
	// Calculate pagination info
	totalPages := (totalCount + pageSize - 1) / pageSize
	hasNextPage := page < totalPages
	hasPreviousPage := page > 1

	// Build PageInfo
	pageInfo := &model.PageInfo{
		HasNextPage:     hasNextPage,
		HasPreviousPage: hasPreviousPage,
		TotalCount:      totalCount,
	}

	return &model.PaymentConnection{
		Nodes:    payments,
		PageInfo: pageInfo,
	}
}

// buildTransactionConnection builds a TransactionConnection response from cash flows and pagination info
func (r *queryResolver) buildTransactionConnection(cashFlows []*models.CashFlow, totalCount int, page int, pageSize int) *model.TransactionConnection {
	// Calculate pagination info
	totalPages := (totalCount + pageSize - 1) / pageSize
	hasNextPage := page < totalPages
	hasPreviousPage := page > 1

	// Build PageInfo
	pageInfo := &model.PageInfo{
		HasNextPage:     hasNextPage,
		HasPreviousPage: hasPreviousPage,
		TotalCount:      totalCount,
	}

	return &model.TransactionConnection{
		Nodes:    cashFlows,
		PageInfo: pageInfo,
	}
}

// mapPaymentFilterToDomain converts a GraphQL PaymentFilter to domain PaymentFilters
func (r *queryResolver) mapPaymentFilterToDomain(filter *model.PaymentFilter) (input.PaymentFilters, error) {
	// Set default pagination
	page := 1
	pageSize := 10
	var orderBy string

	var filters input.PaymentFilters

	if filter != nil {
		// Pagination
		if filter.Pagination != nil {
			page = filter.Pagination.Page
			pageSize = filter.Pagination.PageSize
		}

		// Sorting with field mapping
		if filter.Sort != nil {
			// Map frontend field to database column
			dbField, ok := paymentSortFieldMap[filter.Sort.Field]
			if !ok {
				// Campo no válido, usar default
				dbField = "payments.payment_date"
			}
			orderBy = fmt.Sprintf("%s %s", dbField, filter.Sort.Direction)
		}

		// Status filter - Convert GraphQL enum (uppercase) to domain model (lowercase)
		if filter.Status != nil {
			statusLower := models.PaymentStatus(strings.ToLower(string(*filter.Status)))
			filters.Status = &statusLower
		}

		// Payment method filter
		if filter.PaymentMethod != nil {
			filters.PaymentMethod = filter.PaymentMethod
		}

		// Date range filters
		if filter.StartDate != nil {
			filters.StartDate = filter.StartDate
		}
		if filter.EndDate != nil {
			filters.EndDate = filter.EndDate
		}

		// Amount range filters
		if filter.MinAmount != nil {
			filters.MinAmount = filter.MinAmount
		}
		if filter.MaxAmount != nil {
			filters.MaxAmount = filter.MaxAmount
		}

		// Member filter
		if filter.MemberID != nil {
			memberID, err := parseID(*filter.MemberID)
			if err != nil {
				return input.PaymentFilters{}, err
			}
			filters.MemberID = &memberID
		}
	}

	filters.Page = page
	filters.PageSize = pageSize
	filters.OrderBy = orderBy

	return filters, nil
}
