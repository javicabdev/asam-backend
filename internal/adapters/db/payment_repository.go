package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/javicabdev/asam-backend/internal/domain/models"
	"github.com/javicabdev/asam-backend/internal/ports/output"
	appErrors "github.com/javicabdev/asam-backend/pkg/errors"
)

type paymentRepository struct {
	db *gorm.DB
}

// NewPaymentRepository crea una nueva instancia del repositorio de pagos
// que implementa la interfaz output.PaymentRepository.
func NewPaymentRepository(db *gorm.DB) output.PaymentRepository {
	return &paymentRepository{db: db}
}

// Create crea un nuevo pago y su correspondiente movimiento en el flujo de caja
// Solo crea el cash flow si el pago está confirmado (tiene payment_date)
func (r *paymentRepository) Create(ctx context.Context, payment *models.Payment) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Crear el pago
		if err := tx.Create(payment).Error; err != nil {
			if IsDuplicateKeyError(err) {
				return appErrors.New(appErrors.ErrDuplicateEntry, "payment already exists")
			}
			return appErrors.DB(err, "error creating payment")
		}

		// 2. Solo crear cash flow si el pago está confirmado (tiene payment_date)
		// Los pagos pendientes no generan movimiento de caja hasta que se confirmen
		if payment.PaymentDate != nil {
			cashFlow, err := models.NewFromPayment(payment)
			if err != nil {
				return appErrors.Wrap(err, appErrors.ErrInvalidOperation, "error creating cash flow from payment")
			}

			if err := tx.Create(cashFlow).Error; err != nil {
				return appErrors.DB(err, "error creating cash flow entry")
			}
		}

		return nil
	})
}

func (r *paymentRepository) Update(ctx context.Context, payment *models.Payment) error {
	if err := payment.Validate(); err != nil {
		// Si ya es un AppError, pasarlo directamente
		if appErr, ok := appErrors.AsAppError(err); ok {
			return appErr
		}
		return appErrors.Validation("invalid payment data", "", err.Error())
	}

	result := r.db.WithContext(ctx).Save(payment)
	if result.Error != nil {
		return appErrors.DB(result.Error, "error updating payment")
	}

	if result.RowsAffected == 0 {
		return appErrors.NotFound("payment", nil)
	}

	return nil
}

// UpdatePaymentAndSyncCashFlow actualiza un payment y sincroniza su cashflow asociado en una transacción
func (r *paymentRepository) UpdatePaymentAndSyncCashFlow(ctx context.Context, payment *models.Payment) error {
	if err := payment.Validate(); err != nil {
		if appErr, ok := appErrors.AsAppError(err); ok {
			return appErr
		}
		return appErrors.Validation("invalid payment data", "", err.Error())
	}

	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Actualizar el payment
		result := tx.Save(payment)
		if result.Error != nil {
			return appErrors.DB(result.Error, "error updating payment")
		}

		if result.RowsAffected == 0 {
			return appErrors.NotFound("payment", nil)
		}

		// 2. Buscar si existe un cashflow vinculado
		var cashFlow models.CashFlow
		err := tx.Where("payment_id = ?", payment.ID).First(&cashFlow).Error

		if err != nil {
			// Si no existe cashflow, no hay nada que sincronizar
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil // Éxito, solo se actualizó el payment
			}
			return appErrors.DB(err, "error checking for linked cashflow")
		}

		// 3. Sincronizar el cashflow con los datos del payment
		// Solo si el payment está confirmado (tiene payment_date)
		if payment.PaymentDate != nil {
			oldAmount := cashFlow.Amount
			cashFlow.Amount = payment.Amount
			cashFlow.Date = *payment.PaymentDate
			cashFlow.Detail = fmt.Sprintf("Pago de cuota - %s", payment.Notes)

			result = tx.Save(&cashFlow)
			if result.Error != nil {
				return appErrors.DB(result.Error, "error syncing linked cashflow")
			}

			// Log sync for audit trail
			if oldAmount != payment.Amount {
				fmt.Printf("[SYNC] Payment %d → CashFlow %d: amount %.2f → %.2f\n",
					payment.ID, cashFlow.ID, oldAmount, payment.Amount)
			}
		}

		return nil
	})
}

// ConfirmPaymentWithTransaction confirma un payment y crea su cashflow en una transacción atómica
func (r *paymentRepository) ConfirmPaymentWithTransaction(ctx context.Context, payment *models.Payment) error {
	if err := payment.Validate(); err != nil {
		if appErr, ok := appErrors.AsAppError(err); ok {
			return appErr
		}
		return appErrors.Validation("invalid payment data", "", err.Error())
	}

	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Actualizar el payment
		result := tx.Save(payment)
		if result.Error != nil {
			return appErrors.DB(result.Error, "error confirming payment")
		}

		if result.RowsAffected == 0 {
			return appErrors.NotFound("payment", nil)
		}

		// 2. Verificar si ya existe un cashflow (idempotencia)
		var existingCashFlow models.CashFlow
		err := tx.Where("payment_id = ?", payment.ID).First(&existingCashFlow).Error

		if err == nil {
			// Ya existe cashflow, no crear duplicado (idempotencia)
			return nil
		}

		if !errors.Is(err, gorm.ErrRecordNotFound) {
			// Error diferente a "no encontrado"
			return appErrors.DB(err, "error checking existing cashflow")
		}

		// 3. No existe cashflow, crearlo
		if payment.PaymentDate != nil {
			cashFlow, err := models.NewFromPayment(payment)
			if err != nil {
				return appErrors.Wrap(err, appErrors.ErrInvalidOperation, "error creating cash flow from payment")
			}

			if err := tx.Create(cashFlow).Error; err != nil {
				return appErrors.DB(err, "error creating cash flow entry")
			}
		}

		return nil
	})
}

func (r *paymentRepository) Delete(ctx context.Context, id uint) error {
	result := r.db.WithContext(ctx).Delete(&models.Payment{}, id)
	if result.Error != nil {
		return appErrors.DB(result.Error, "error deleting payment")
	}

	if result.RowsAffected == 0 {
		return appErrors.NotFound("payment", nil)
	}

	return nil
}

func (r *paymentRepository) FindByID(ctx context.Context, id uint) (*models.Payment, error) {
	var payment models.Payment
	result := r.db.WithContext(ctx).
		Preload("Member").
		Preload("MembershipFee").
		First(&payment, id)

	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil // Patrón consistente: nil, nil para "no encontrado"
		}
		return nil, appErrors.DB(result.Error, "error finding payment")
	}

	return &payment, nil
}

func (r *paymentRepository) FindByMember(ctx context.Context, memberID uint, from, to time.Time) ([]models.Payment, error) {
	var payments []models.Payment

	result := r.db.WithContext(ctx).
		Preload("Member").
		Preload("MembershipFee").
		Where("member_id = ? AND (payment_date BETWEEN ? AND ? OR payment_date IS NULL)", memberID, from, to).
		Find(&payments)

	if result.Error != nil {
		return nil, appErrors.DB(result.Error, "error finding member payments")
	}

	return payments, nil
}

func (r *paymentRepository) FindByFamily(ctx context.Context, familyID uint, from, to time.Time) ([]models.Payment, error) {
	var payments []models.Payment

	// Buscar pagos del miembro origen de la familia
	// Primero obtenemos el miembro origen
	var family models.Family
	if err := r.db.WithContext(ctx).First(&family, familyID).Error; err != nil {
		return nil, appErrors.DB(err, "error finding family")
	}

	if family.MiembroOrigenID == nil {
		return []models.Payment{}, nil // Familia sin miembro origen no tiene pagos
	}

	result := r.db.WithContext(ctx).
		Preload("Member").
		Preload("MembershipFee").
		Where("member_id = ? AND (payment_date BETWEEN ? AND ? OR payment_date IS NULL)", *family.MiembroOrigenID, from, to).
		Find(&payments)

	if result.Error != nil {
		return nil, appErrors.DB(result.Error, "error finding family payments")
	}

	return payments, nil
}

// FindByMemberAndFee returns every payment of a member linked to a fee, in any status.
func (r *paymentRepository) FindByMemberAndFee(ctx context.Context, memberID, feeID uint) ([]models.Payment, error) {
	var payments []models.Payment

	result := r.db.WithContext(ctx).
		Where("member_id = ? AND membership_fee_id = ?", memberID, feeID).
		Find(&payments)

	if result.Error != nil {
		return nil, appErrors.DB(result.Error, "error finding member payments for fee")
	}

	return payments, nil
}

// CountByFeeAndStatus counts the payments of a fee in the given status.
func (r *paymentRepository) CountByFeeAndStatus(ctx context.Context, feeID uint, status models.PaymentStatus) (int64, error) {
	var count int64

	result := r.db.WithContext(ctx).
		Model(&models.Payment{}).
		Where("membership_fee_id = ? AND status = ?", feeID, status).
		Count(&count)

	if result.Error != nil {
		return 0, appErrors.DB(result.Error, "error counting fee payments")
	}

	return count, nil
}

// HasPendingPayments verifica si un miembro tiene pagos pendientes
func (r *paymentRepository) HasPendingPayments(ctx context.Context, memberID uint) (bool, error) {
	var count int64

	result := r.db.WithContext(ctx).
		Model(&models.Payment{}).
		Where("member_id = ? AND status = ?", memberID, models.PaymentStatusPending).
		Count(&count)

	if result.Error != nil {
		return false, appErrors.DB(result.Error, "error checking pending payments")
	}

	return count > 0, nil
}

// HasInitialPayment checks if an initial payment already exists for the given member
func (r *paymentRepository) HasInitialPayment(ctx context.Context, memberID *uint, familyID *uint) (bool, error) {
	var exists bool

	// Determine which member to check
	var targetMemberID uint
	switch {
	case memberID != nil && *memberID != 0:
		targetMemberID = *memberID
	case familyID != nil && *familyID != 0:
		// Get family's origin member
		var family models.Family
		if err := r.db.WithContext(ctx).First(&family, *familyID).Error; err != nil {
			return false, appErrors.DB(err, "error finding family")
		}
		if family.MiembroOrigenID == nil {
			return false, nil // No origin member, no payment
		}
		targetMemberID = *family.MiembroOrigenID
	default:
		return false, appErrors.NewValidationError(
			"either memberID or familyID must be provided",
			map[string]string{
				"memberID": "required if familyID not provided",
				"familyID": "required if memberID not provided",
			},
		)
	}

	// Build query to check for existing initial payment
	query := r.db.WithContext(ctx).
		Model(&models.Payment{}).
		Select("1").
		Where("membership_fee_id IS NOT NULL").
		Where("member_id = ?", targetMemberID)

	// Use SELECT EXISTS for optimal performance
	result := r.db.WithContext(ctx).Raw(
		"SELECT EXISTS(?)",
		query,
	).Scan(&exists)

	if result.Error != nil {
		return false, appErrors.DB(result.Error, "error checking for existing initial payment")
	}

	return exists, nil
}

// FindAll retrieves all payments matching the given filters
func (r *paymentRepository) FindAll(ctx context.Context, filters *output.PaymentRepositoryFilters) ([]models.Payment, error) {
	var payments []models.Payment

	query := r.buildBaseQuery(ctx, filters)
	query = r.applyFilters(query, filters)
	query = r.applyPagination(query, filters)

	if err := query.Find(&payments).Error; err != nil {
		return nil, appErrors.DB(err, "error finding payments")
	}

	return payments, nil
}

// buildBaseQuery constructs the base query with joins and preloads
func (r *paymentRepository) buildBaseQuery(ctx context.Context, filters *output.PaymentRepositoryFilters) *gorm.DB {
	query := r.db.WithContext(ctx)

	// Determine if we need JOINs for sorting
	needsJoins := filters != nil && filters.OrderBy != "" &&
		(strings.Contains(filters.OrderBy, "Member__") || strings.Contains(filters.OrderBy, "MembershipFee__"))

	if needsJoins {
		// Use JOINs when sorting by related fields
		return query.
			Select("payments.*"). // Only select payment columns to avoid ambiguity
			Joins("LEFT JOIN members ON members.id = payments.member_id").
			Joins("LEFT JOIN membership_fees ON membership_fees.id = payments.membership_fee_id").
			Preload("Member").
			Preload("MembershipFee")
	}

	// Use Preload for standard queries
	return query.
		Preload("Member").
		Preload("MembershipFee")
}

// applyFilters applies all filters to the query
func (r *paymentRepository) applyFilters(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters == nil {
		return query
	}

	query = r.applyStatusFilter(query, filters)
	query = r.applyPaymentMethodFilter(query, filters)
	query = r.applyDateRangeFilters(query, filters)
	query = r.applyAmountRangeFilters(query, filters)
	query = r.applyMemberFilter(query, filters)
	query = r.applyOrdering(query, filters)

	return query
}

// applyStatusFilter applies status filter
func (r *paymentRepository) applyStatusFilter(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters.Status != nil {
		return query.Where("payments.status = ?", *filters.Status)
	}
	return query
}

// applyPaymentMethodFilter applies payment method filter
func (r *paymentRepository) applyPaymentMethodFilter(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters.PaymentMethod != nil && *filters.PaymentMethod != "" {
		return query.Where("LOWER(payments.payment_method) LIKE LOWER(?)", "%"+*filters.PaymentMethod+"%")
	}
	return query
}

// applyDateRangeFilters applies date range filters
func (r *paymentRepository) applyDateRangeFilters(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters.StartDate != nil {
		query = query.Where("payments.payment_date >= ?", *filters.StartDate)
	}
	if filters.EndDate != nil {
		query = query.Where("payments.payment_date <= ?", *filters.EndDate)
	}
	return query
}

// applyAmountRangeFilters applies amount range filters
func (r *paymentRepository) applyAmountRangeFilters(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters.MinAmount != nil {
		query = query.Where("payments.amount >= ?", *filters.MinAmount)
	}
	if filters.MaxAmount != nil {
		query = query.Where("payments.amount <= ?", *filters.MaxAmount)
	}
	return query
}

// applyMemberFilter applies member filter
func (r *paymentRepository) applyMemberFilter(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters.MemberID != nil {
		return query.Where("payments.member_id = ?", *filters.MemberID)
	}
	return query
}

// applyOrdering applies ordering to the query
func (r *paymentRepository) applyOrdering(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters.OrderBy != "" {
		// Replace preload aliases with actual JOIN column names
		orderBy := filters.OrderBy
		orderBy = strings.ReplaceAll(orderBy, "Member__", "members.")
		orderBy = strings.ReplaceAll(orderBy, "MembershipFee__", "membership_fees.")
		return query.Order(orderBy)
	}
	return query
}

// applyPagination applies pagination to the query
func (r *paymentRepository) applyPagination(query *gorm.DB, filters *output.PaymentRepositoryFilters) *gorm.DB {
	if filters == nil {
		return query
	}

	if filters.Limit > 0 {
		query = query.Limit(filters.Limit)
	}
	if filters.Offset > 0 {
		query = query.Offset(filters.Offset)
	}
	return query
}

// CountAll returns the total count of payments matching the given filters
func (r *paymentRepository) CountAll(ctx context.Context, filters *output.PaymentRepositoryFilters) (int64, error) {
	var count int64

	query := r.db.WithContext(ctx).Model(&models.Payment{})

	if filters != nil {
		// Apply the same filters as FindAll (excluding pagination)
		if filters.Status != nil {
			query = query.Where("payments.status = ?", *filters.Status)
		}
		if filters.PaymentMethod != nil && *filters.PaymentMethod != "" {
			query = query.Where("LOWER(payments.payment_method) LIKE LOWER(?)", "%"+*filters.PaymentMethod+"%")
		}
		if filters.StartDate != nil {
			query = query.Where("payments.payment_date >= ?", *filters.StartDate)
		}
		if filters.EndDate != nil {
			query = query.Where("payments.payment_date <= ?", *filters.EndDate)
		}
		if filters.MinAmount != nil {
			query = query.Where("payments.amount >= ?", *filters.MinAmount)
		}
		if filters.MaxAmount != nil {
			query = query.Where("payments.amount <= ?", *filters.MaxAmount)
		}
		if filters.MemberID != nil {
			query = query.Where("payments.member_id = ?", *filters.MemberID)
		}
	}

	if err := query.Count(&count).Error; err != nil {
		return 0, appErrors.DB(err, "error counting payments")
	}

	return count, nil
}

// CreateWithTx creates a payment within a transaction (without creating CashFlow)
func (r *paymentRepository) CreateWithTx(ctx context.Context, tx output.Transaction, payment *models.Payment) error {
	gormTx, ok := tx.(*gormTransaction)
	if !ok {
		return appErrors.New(appErrors.ErrInternalError, "invalid transaction type")
	}

	result := gormTx.tx.WithContext(ctx).Create(payment)
	if result.Error != nil {
		if IsDuplicateKeyError(result.Error) {
			return appErrors.New(appErrors.ErrDuplicateEntry, "payment already exists")
		}
		return appErrors.DB(result.Error, "error creating payment")
	}
	return nil
}

// MembershipFeeRepository
type membershipFeeRepository struct {
	db *gorm.DB
}

// NewMembershipFeeRepository crea una nueva instancia del repositorio de cuotas de membresía
// que implementa la interfaz output.MembershipFeeRepository.
func NewMembershipFeeRepository(db *gorm.DB) output.MembershipFeeRepository {
	return &membershipFeeRepository{db: db}
}

func (r *membershipFeeRepository) Create(ctx context.Context, fee *models.MembershipFee) error {
	result := r.db.WithContext(ctx).Create(fee)
	if result.Error != nil {
		if IsDuplicateKeyError(result.Error) {
			return appErrors.New(appErrors.ErrDuplicateEntry, "membership fee already exists for this period")
		}
		return appErrors.DB(result.Error, "error creating membership fee")
	}
	return nil
}

func (r *membershipFeeRepository) Update(ctx context.Context, fee *models.MembershipFee) error {
	result := r.db.WithContext(ctx).Save(fee)
	if result.Error != nil {
		return appErrors.DB(result.Error, "error updating membership fee")
	}

	if result.RowsAffected == 0 {
		return appErrors.NotFound("membership fee", nil)
	}

	return nil
}

func (r *membershipFeeRepository) FindByYear(ctx context.Context, year int) (*models.MembershipFee, error) {
	var fee models.MembershipFee

	result := r.db.WithContext(ctx).
		Where("year = ?", year).
		First(&fee)

	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, appErrors.DB(result.Error, "error finding annual membership fee")
	}

	return &fee, nil
}

func (r *membershipFeeRepository) FindPendingByMember(ctx context.Context, memberID uint) ([]models.MembershipFee, error) {
	var fees []models.MembershipFee

	// Buscar cuotas que tienen pagos pendientes para un miembro específico
	// Nota: Ahora consultamos el estado del Payment, no del MembershipFee
	query := r.db.WithContext(ctx).
		Joins("INNER JOIN payments ON membership_fees.id = payments.membership_fee_id").
		Where("payments.status = ?", models.PaymentStatusPending)

	// Filtrar por miembro específico
	if memberID != 0 {
		query = query.Where("payments.member_id = ?", memberID)
	}

	result := query.Distinct().Find(&fees)

	if result.Error != nil {
		return nil, appErrors.DB(result.Error, "error finding pending membership fees")
	}

	return fees, nil
}

func (r *membershipFeeRepository) FindByID(ctx context.Context, id uint) (*models.MembershipFee, error) {
	var fee models.MembershipFee

	result := r.db.WithContext(ctx).First(&fee, id)

	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil // Patrón consistente: nil, nil para "no encontrado"
		}
		return nil, appErrors.DB(result.Error, "error finding membership fee")
	}

	return &fee, nil
}

// FindByYearWithTx finds a membership fee by year within a transaction
func (r *membershipFeeRepository) FindByYearWithTx(ctx context.Context, tx output.Transaction, year int) (*models.MembershipFee, error) {
	gormTx, ok := tx.(*gormTransaction)
	if !ok {
		return nil, appErrors.New(appErrors.ErrInternalError, "invalid transaction type")
	}

	var fee models.MembershipFee
	result := gormTx.tx.WithContext(ctx).
		Where("year = ?", year).
		First(&fee)

	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, appErrors.DB(result.Error, "error finding annual membership fee")
	}

	return &fee, nil
}

// CreateWithTx creates a membership fee within a transaction
func (r *membershipFeeRepository) CreateWithTx(ctx context.Context, tx output.Transaction, fee *models.MembershipFee) error {
	gormTx, ok := tx.(*gormTransaction)
	if !ok {
		return appErrors.New(appErrors.ErrInternalError, "invalid transaction type")
	}

	result := gormTx.tx.WithContext(ctx).Create(fee)
	if result.Error != nil {
		if IsDuplicateKeyError(result.Error) {
			return appErrors.New(appErrors.ErrDuplicateEntry, "membership fee already exists for this period")
		}
		return appErrors.DB(result.Error, "error creating membership fee")
	}
	return nil
}

// FindAll retrieves all membership fees with pagination, ordered by year descending
func (r *membershipFeeRepository) FindAll(ctx context.Context, limit, offset int) ([]models.MembershipFee, int64, error) {
	var fees []models.MembershipFee
	var total int64

	// Count total
	if err := r.db.WithContext(ctx).Model(&models.MembershipFee{}).Count(&total).Error; err != nil {
		return nil, 0, appErrors.DB(err, "error counting membership fees")
	}

	// Get paginated results ordered by year descending (most recent first)
	query := r.db.WithContext(ctx).
		Order("year DESC")

	if limit > 0 {
		query = query.Limit(limit)
	}
	if offset > 0 {
		query = query.Offset(offset)
	}

	if err := query.Find(&fees).Error; err != nil {
		return nil, 0, appErrors.DB(err, "error finding membership fees")
	}

	return fees, total, nil
}

// GetDefaultersData obtiene información agregada de socios morosos en una sola query optimizada.
// Usa CTEs y agregaciones SQL para evitar el problema N+1 de hacer una query por cada miembro.
func (r *paymentRepository) GetDefaultersData(ctx context.Context) ([]output.DefaulterData, error) {
	// Query optimizada que obtiene toda la información de morosos en una sola consulta
	query := `
	WITH
	-- CTE 1: Identificar miembros con pagos vencidos
	members_with_overdue AS (
		SELECT DISTINCT
			p.member_id,
			COUNT(*) FILTER (WHERE p.status = @pending AND mf.due_date < NOW()) as overdue_count,
			MIN(mf.due_date) FILTER (WHERE p.status = @pending AND mf.due_date < NOW()) as oldest_pending_due
		FROM payments p
		INNER JOIN membership_fees mf ON p.membership_fee_id = mf.id
		WHERE p.membership_fee_id IS NOT NULL
		  AND p.deleted_at IS NULL
		  AND mf.deleted_at IS NULL
		GROUP BY p.member_id
		HAVING COUNT(*) FILTER (WHERE p.status = @pending AND mf.due_date < NOW()) > 0
	),
	-- CTE 2: Calcular agregaciones de pagos por miembro
	payment_aggregations AS (
		SELECT
			p.member_id,
			COALESCE(SUM(p.amount) FILTER (WHERE p.status = @paid), 0) as total_paid,
			MAX(p.payment_date) FILTER (WHERE p.status = @paid) as last_payment_date
		FROM payments p
		WHERE p.deleted_at IS NULL
		  AND p.payment_date >= NOW() - INTERVAL '1 year'
		GROUP BY p.member_id
	)
	-- Query principal: Unir con datos del miembro
	SELECT
		m.id as member_id,
		m.membership_number as numero_socio,
		CONCAT(m.name, ' ', m.surnames) as full_name,
		COALESCE(m.email, '') as email,
		mwo.overdue_count,
		mwo.oldest_pending_due,
		COALESCE(pa.total_paid, 0) as total_paid,
		pa.last_payment_date
	FROM members_with_overdue mwo
	INNER JOIN members m ON m.id = mwo.member_id
	LEFT JOIN payment_aggregations pa ON pa.member_id = mwo.member_id
	ORDER BY mwo.oldest_pending_due ASC
	`

	// Estructura para escanear los resultados de la query
	type queryResult struct {
		MemberID         uint
		NumeroSocio      string
		FullName         string
		Email            string
		OverdueCount     int
		OldestPendingDue time.Time
		TotalPaid        float64
		LastPaymentDate  *time.Time
	}

	// Los estados se pasan como parámetros desde las constantes del modelo: con
	// literales en el SQL ('PENDING'/'PAID') la query no coincidía con los valores
	// guardados ("pending"/"paid") y la lista de morosos salía siempre vacía.
	var results []queryResult
	if err := r.db.WithContext(ctx).Raw(query,
		sql.Named("pending", models.PaymentStatusPending),
		sql.Named("paid", models.PaymentStatusPaid),
	).Scan(&results).Error; err != nil {
		return nil, appErrors.DB(err, "error getting defaulters data")
	}

	// Convertir resultados a DefaulterData
	defaultersData := make([]output.DefaulterData, len(results))
	for i, result := range results {
		defaultersData[i] = output.DefaulterData{
			MemberID:         result.MemberID,
			NumeroSocio:      result.NumeroSocio,
			FullName:         result.FullName,
			Email:            result.Email,
			OverdueCount:     result.OverdueCount,
			OldestPendingDue: result.OldestPendingDue,
			TotalPaid:        result.TotalPaid,
			LastPaymentDate:  result.LastPaymentDate,
		}
	}

	// Cargar pending payments y payment history para cada miembro
	// Esto se hace en 2 queries adicionales (una por tipo) en lugar de N queries
	if len(defaultersData) > 0 {
		memberIDs := make([]uint, len(defaultersData))
		for i, d := range defaultersData {
			memberIDs[i] = d.MemberID
		}

		// Cargar pending payments para todos los miembros morosos
		// embedded: sin él GORM trata MembershipFee como relación y no rellena
		// sus campos con las columnas planas de membership_fees.*
		var allPendingPayments []struct {
			MemberID        uint
			MembershipFee   models.MembershipFee `gorm:"embedded"`
			MembershipFeeID uint
		}

		err := r.db.WithContext(ctx).
			Table("payments").
			Select("payments.member_id, membership_fees.*, payments.membership_fee_id").
			Joins("INNER JOIN membership_fees ON payments.membership_fee_id = membership_fees.id").
			Where("payments.member_id IN ?", memberIDs).
			Where("payments.status = ?", models.PaymentStatusPending).
			Where("membership_fees.due_date < ?", time.Now()).
			Where("payments.deleted_at IS NULL").
			Where("membership_fees.deleted_at IS NULL").
			Order("membership_fees.due_date ASC").
			Scan(&allPendingPayments).Error

		if err != nil {
			return nil, appErrors.DB(err, "error loading pending payments")
		}

		// Cargar payment history para todos los miembros morosos
		var allPaymentHistory []models.Payment
		from := time.Now().AddDate(-1, 0, 0)
		err = r.db.WithContext(ctx).
			Preload("MembershipFee").
			Where("member_id IN ?", memberIDs).
			Where("payment_date >= ? OR payment_date IS NULL", from).
			Where("deleted_at IS NULL").
			Order("payment_date DESC").
			Find(&allPaymentHistory).Error

		if err != nil {
			return nil, appErrors.DB(err, "error loading payment history")
		}

		// Mapear pending payments y payment history a cada miembro
		pendingByMember := make(map[uint][]models.MembershipFee)
		for _, pp := range allPendingPayments {
			pendingByMember[pp.MemberID] = append(pendingByMember[pp.MemberID], pp.MembershipFee)
		}

		historyByMember := make(map[uint][]models.Payment)
		for _, ph := range allPaymentHistory {
			historyByMember[ph.MemberID] = append(historyByMember[ph.MemberID], ph)
		}

		// Asignar a cada defaulter
		for i := range defaultersData {
			memberID := defaultersData[i].MemberID
			defaultersData[i].PendingPayments = pendingByMember[memberID]
			defaultersData[i].PaymentHistory = historyByMember[memberID]
		}
	}

	return defaultersData, nil
}
