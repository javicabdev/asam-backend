package output

import (
	"context"
	"time"

	"github.com/javicabdev/asam-backend/internal/domain/models"
)

// PaymentRepository define las operaciones para persistir pagos
type PaymentRepository interface {
	Create(ctx context.Context, payment *models.Payment) error
	Update(ctx context.Context, payment *models.Payment) error
	Delete(ctx context.Context, id uint) error
	FindByID(ctx context.Context, id uint) (*models.Payment, error)
	FindByMember(ctx context.Context, memberID uint, from, to time.Time) ([]models.Payment, error)
	FindByFamily(ctx context.Context, familyID uint, from, to time.Time) ([]models.Payment, error)
	HasInitialPayment(ctx context.Context, memberID *uint, familyID *uint) (bool, error)
	// FindByMemberAndFee returns every payment of a member linked to a fee, in any status
	FindByMemberAndFee(ctx context.Context, memberID, feeID uint) ([]models.Payment, error)
	// CountByFeeAndStatus counts the payments of a fee in the given status
	CountByFeeAndStatus(ctx context.Context, feeID uint, status models.PaymentStatus) (int64, error)
	FindAll(ctx context.Context, filters *PaymentRepositoryFilters) ([]models.Payment, error)
	CountAll(ctx context.Context, filters *PaymentRepositoryFilters) (int64, error)

	// GetDefaultersData obtiene información agregada de socios morosos en una sola query optimizada
	GetDefaultersData(ctx context.Context) ([]DefaulterData, error)

	// HasPendingPayments verifica si un miembro tiene pagos pendientes
	HasPendingPayments(ctx context.Context, memberID uint) (bool, error)

	// Transaction support
	CreateWithTx(ctx context.Context, tx Transaction, payment *models.Payment) error

	// UpdatePaymentAndSyncCashFlow actualiza un payment y sincroniza su cashflow asociado en una transacción
	// Si el payment tiene un cashflow vinculado, lo actualiza con los mismos datos
	// Garantiza consistencia de datos mediante transacción ACID
	UpdatePaymentAndSyncCashFlow(ctx context.Context, payment *models.Payment) error

	// ConfirmPaymentWithTransaction confirma un payment y crea su cashflow en una transacción atómica
	// Garantiza que ambos Payment y CashFlow se crean/actualizan juntos o ninguno
	ConfirmPaymentWithTransaction(ctx context.Context, payment *models.Payment) error
}

// DefaulterData contiene información agregada de un socio moroso
type DefaulterData struct {
	MemberID         uint
	NumeroSocio      string
	FullName         string
	Email            string
	OverdueCount     int
	OldestPendingDue time.Time
	TotalPaid        float64
	LastPaymentDate  *time.Time
	PendingPayments  []models.MembershipFee
	PaymentHistory   []models.Payment
}

// PaymentRepositoryFilters defines database-level filters for payment queries
type PaymentRepositoryFilters struct {
	Status        *models.PaymentStatus
	PaymentMethod *string
	StartDate     *time.Time
	EndDate       *time.Time
	MinAmount     *float64
	MaxAmount     *float64
	MemberID      *uint
	Offset        int
	Limit         int
	OrderBy       string
}

// MembershipFeeRepository define las operaciones para persistir cuotas de membresía
type MembershipFeeRepository interface {
	Create(ctx context.Context, fee *models.MembershipFee) error
	Update(ctx context.Context, fee *models.MembershipFee) error
	FindByID(ctx context.Context, id uint) (*models.MembershipFee, error)
	FindByYear(ctx context.Context, year int) (*models.MembershipFee, error)
	FindPendingByMember(ctx context.Context, memberID uint) ([]models.MembershipFee, error)
	FindAll(ctx context.Context, limit, offset int) ([]models.MembershipFee, int64, error)

	// Transaction support
	FindByYearWithTx(ctx context.Context, tx Transaction, year int) (*models.MembershipFee, error)
	CreateWithTx(ctx context.Context, tx Transaction, fee *models.MembershipFee) error
}
