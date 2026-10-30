package out

import (
	"context"
	"time"

	"trample-back/internal/domain/auth"
)

// PasswordResetRepository guarda y consume los tokens de "olvidé mi contraseña".
// Los tokens llegan siempre como hash (SHA-256 en hex), nunca en claro.
type PasswordResetRepository interface {
	FindByEmail(ctx context.Context, email string) (auth.User, error)
	// FindByPasswordResetToken devuelve ErrUserNotFound si ningún usuario tiene ese hash.
	FindByPasswordResetToken(ctx context.Context, tokenHash string) (auth.User, error)
	// SetPasswordResetToken guarda un token nuevo (reemplaza el anterior).
	SetPasswordResetToken(ctx context.Context, id, tokenHash string, expiresAt time.Time) error
	// ConsumePasswordResetToken cambia la contraseña del dueño del token si no ha
	// vencido a `now`, borra el token y marca el correo como verificado (abrir el
	// enlace prueba que el correo es suyo). Devuelve ErrUserNotFound si no aplica.
	ConsumePasswordResetToken(ctx context.Context, tokenHash, passwordHash string, now time.Time) error
}

// PasswordResetMailer envía el enlace para restablecer la contraseña.
type PasswordResetMailer interface {
	SendPasswordReset(ctx context.Context, to, name, resetURL string) error
}
