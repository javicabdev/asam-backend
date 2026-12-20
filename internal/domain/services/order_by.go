package services

import "strings"

// isValidOrderBy reports whether orderBy is exactly "<column>" or
// "<column> ASC|DESC" for one of the given columns. Repositories pass the
// clause to the database as it is, so anything else must be rejected here:
// checking only the first word would let "name ,(SELECT ...)" through.
func isValidOrderBy(orderBy string, columns map[string]bool) bool {
	parts := strings.Fields(orderBy)
	switch len(parts) {
	case 1:
		return columns[parts[0]]
	case 2:
		direction := strings.ToUpper(parts[1])
		return columns[parts[0]] && (direction == "ASC" || direction == "DESC")
	default:
		return false
	}
}
