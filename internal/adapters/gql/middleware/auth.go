// Package middleware provides HTTP and GraphQL middleware components for the ASAM backend.
// It includes authentication, authorization, error handling, and request processing middleware.
package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/parser"
	"go.uber.org/zap"

	"github.com/javicabdev/asam-backend/internal/domain/models"
	"github.com/javicabdev/asam-backend/internal/ports/input"
	"github.com/javicabdev/asam-backend/pkg/auth"
	"github.com/javicabdev/asam-backend/pkg/constants"
	appErrors "github.com/javicabdev/asam-backend/pkg/errors"
	"github.com/javicabdev/asam-backend/pkg/logger"
)

// publicRootFields are the root fields of the schema that can be resolved
// without a session. A request is public only when every root field it
// selects is in this set, so what decides is the document the server is going
// to execute, not the operation name, which the client is free to choose.
//
// __schema and __type are only served in development (introspection is not
// enabled otherwise) and __typename reveals nothing.
var publicRootFields = map[string]bool{
	"login":                   true,
	"refreshToken":            true,
	"health":                  true,
	"ping":                    true,
	"verifyEmail":             true,
	"resendVerificationEmail": true,
	"requestPasswordReset":    true,
	"resetPasswordWithToken":  true,
	"__schema":                true,
	"__type":                  true,
	"__typename":              true,
}

// gqlRequestBody is used to decode the operation name and query from the request body.
type gqlRequestBody struct {
	OperationName string `json:"operationName"`
	Query         string `json:"query"`
}

// AuthMiddleware es el punto de entrada del middleware de autenticación.
func AuthMiddleware(authService input.AuthService, logger logger.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handleAuthRequest(w, r, next, authService, logger)
		})
	}
}

// handleAuthRequest es el orquestador principal de la lógica de autenticación.
func handleAuthRequest(w http.ResponseWriter, r *http.Request, next http.Handler, authService input.AuthService, logger logger.Logger) {
	if isExemptRequest(r) {
		next.ServeHTTP(w, r)
		return
	}

	body, err := readGQLRequestBody(r)
	if err != nil {
		logger.Error("[AUTH] Could not parse GraphQL request", zap.Error(err))
		respondWithBadRequest(w, "Invalid GraphQL request body")
		return
	}

	public, err := selectsOnlyPublicFields(body)
	if err != nil {
		logger.Warn("[AUTH] Could not determine the GraphQL operation. Rejecting as Bad Request.",
			zap.String("path", r.URL.Path),
			zap.String("method", r.Method),
			zap.String("ip", getClientIP(r)),
			zap.Error(err),
		)
		respondWithBadRequest(w, "Bad Request: Could not determine GraphQL operation.")
		return
	}

	if public {
		// Public operations still need the client address: the login rate
		// limiter and the audit trail key on it.
		ctx := withClientInfo(r.Context(), getClientIP(r), r.UserAgent())
		next.ServeHTTP(w, r.WithContext(ctx))
		return
	}

	handlePrivateOperation(w, r, next, authService, logger, operationNameOf(body))
}

// handlePrivateOperation gestiona la lógica para operaciones que requieren un token válido.
func handlePrivateOperation(w http.ResponseWriter, r *http.Request, next http.Handler, authService input.AuthService, logger logger.Logger, operationName string) {
	authHeader := r.Header.Get("authorization")
	token, err := validateAuthHeader(authHeader)
	if err != nil {
		handleAuthFailure(w, err.Error(), logger, operationName, getClientIP(r), nil)
		return
	}

	user, err := authService.ValidateToken(r.Context(), token)
	if err != nil {
		msg := "Token inválido o expirado"
		if appErr, ok := appErrors.AsAppError(err); ok {
			msg = appErr.Message
		}
		handleAuthFailure(w, msg, logger, operationName, getClientIP(r), err)
		return
	}

	if user == nil {
		handleAuthFailure(w, "Token válido pero no se encontró el usuario", logger, operationName, getClientIP(r), nil)
		return
	}

	ctx := enrichContextWithUserInfo(r.Context(), user, token, getClientIP(r), r.UserAgent())

	next.ServeHTTP(w, r.WithContext(ctx))
}

// --- Package-Shared Helper Functions ---

var operationNameRegex = regexp.MustCompile(`(?i)(?:mutation|query)\s+(\w+)`)

// readGQLRequestBody decodes the GraphQL request and leaves the body readable
// for the handlers that run after the middleware.
func readGQLRequestBody(r *http.Request) (gqlRequestBody, error) {
	var reqBody gqlRequestBody
	if r.Method != http.MethodPost || r.Body == nil {
		return reqBody, nil
	}

	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		return reqBody, fmt.Errorf("error reading request body: %w", err)
	}
	r.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

	if len(bodyBytes) == 0 {
		return reqBody, nil
	}

	if err := json.Unmarshal(bodyBytes, &reqBody); err != nil {
		return reqBody, fmt.Errorf("error unmarshaling gql request body: %w", err)
	}
	return reqBody, nil
}

// selectsOnlyPublicFields reports whether the operation the server would
// execute for this request touches nothing but public root fields. It picks
// the operation the same way the executor does (by operationName, or the only
// one in the document) and fails when there is no such operation.
func selectsOnlyPublicFields(body gqlRequestBody) (bool, error) {
	if strings.TrimSpace(body.Query) == "" {
		return false, errors.New("request has no query")
	}

	doc, err := parser.ParseQuery(&ast.Source{Input: body.Query})
	if err != nil {
		return false, fmt.Errorf("invalid query: %w", err)
	}

	operation := doc.Operations.ForName(body.OperationName)
	if operation == nil {
		return false, fmt.Errorf("operation %q not found in the query", body.OperationName)
	}
	if operation.Operation == ast.Subscription {
		return false, nil
	}

	return isPublicSelection(operation.SelectionSet, doc.Fragments, map[string]bool{}), nil
}

// isPublicSelection walks a root selection set, following fragments, and
// reports whether it is non-empty and made only of public root fields.
// Anything it cannot resolve counts as private.
func isPublicSelection(selections ast.SelectionSet, fragments ast.FragmentDefinitionList, visiting map[string]bool) bool {
	if len(selections) == 0 {
		return false
	}

	for _, selection := range selections {
		switch sel := selection.(type) {
		case *ast.Field:
			if !publicRootFields[sel.Name] {
				return false
			}
		case *ast.InlineFragment:
			if !isPublicSelection(sel.SelectionSet, fragments, visiting) {
				return false
			}
		case *ast.FragmentSpread:
			fragment := fragments.ForName(sel.Name)
			if fragment == nil || visiting[sel.Name] {
				return false
			}
			visiting[sel.Name] = true
			public := isPublicSelection(fragment.SelectionSet, fragments, visiting)
			delete(visiting, sel.Name)
			if !public {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// operationNameOf returns a name for logs: the one the client sent or, failing
// that, the first one declared in the query. It is never used for decisions.
func operationNameOf(body gqlRequestBody) string {
	if body.OperationName != "" {
		return body.OperationName
	}
	if matches := operationNameRegex.FindStringSubmatch(body.Query); len(matches) > 1 {
		return matches[1]
	}
	return ""
}

// getOperationName returns the operation name of a request, for logging only.
func getOperationName(r *http.Request) (string, error) {
	body, err := readGQLRequestBody(r)
	if err != nil {
		return "", err
	}
	return operationNameOf(body), nil
}

func isExemptRequest(r *http.Request) bool {
	return r.Method == http.MethodOptions ||
		strings.Contains(r.URL.Path, "playground")
}

func validateAuthHeader(authHeader string) (string, error) {
	if authHeader == "" {
		return "", appErrors.NewUnauthorizedError()
	}
	parts := strings.Split(authHeader, " ")
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") || parts[1] == "" {
		return "", appErrors.NewUnauthorizedError()
	}
	return parts[1], nil
}

func enrichContextWithUserInfo(ctx context.Context, user *models.User, token, clientIP, userAgent string) context.Context {
	ctx = context.WithValue(ctx, constants.UserContextKey, user)
	ctx = context.WithValue(ctx, constants.AuthorizedContextKey, true)
	ctx = context.WithValue(ctx, constants.AuthTokenContextKey, token)
	ctx = context.WithValue(ctx, constants.UserIDContextKey, user.ID)
	ctx = context.WithValue(ctx, constants.UserRoleContextKey, user.Role)
	return withClientInfo(ctx, clientIP, userAgent)
}

func withClientInfo(ctx context.Context, clientIP, userAgent string) context.Context {
	ctx = context.WithValue(ctx, constants.IPContextKey, clientIP)
	return context.WithValue(ctx, constants.UserAgentContextKey, userAgent)
}

func handleAuthFailure(w http.ResponseWriter, msg string, logger logger.Logger, operation, clientIP string, err error) {
	logFields := []zap.Field{zap.String("operation", operation), zap.String("ip", clientIP)}
	if err != nil {
		logFields = append(logFields, zap.Error(err))
	}
	logger.Warn("Authentication error", logFields...)
	respondWithAuthError(w, msg)
}

func getClientIP(r *http.Request) string {
	return auth.ClientIP(r)
}

func respondWithAuthError(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	response := map[string]any{
		responseKeyErrors: []gqlerror.Error{
			{
				Message: message,
				Extensions: map[string]any{
					extensionKeyCode: appErrors.ErrUnauthorized,
				},
			},
		},
		"data": nil,
	}
	_ = json.NewEncoder(w).Encode(response)
}

func respondWithBadRequest(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	response := map[string]any{
		responseKeyErrors: []gqlerror.Error{
			{
				Message: message,
				Extensions: map[string]any{
					extensionKeyCode: "BAD_REQUEST",
				},
			},
		},
		"data": nil,
	}
	_ = json.NewEncoder(w).Encode(response)
}
