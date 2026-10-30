package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"trample-back/internal/domain/auth"
	"trample-back/internal/ports/out"

	"golang.org/x/crypto/bcrypt"
)

// PasswordResetUseCase maneja "olvidé mi contraseña": manda el enlace por correo
// y cambia la contraseña con el token de ese enlace. En la BD solo queda el hash
// del token, así una fuga de la tabla no sirve para tomar cuentas.
type PasswordResetUseCase struct {
	users   out.PasswordResetRepository
	mailer  out.PasswordResetMailer
	siteURL string
	now     func() time.Time
	// async permite a los tests esperar el envío; en producción es `go f()`.
	async func(func())
}

func NewPasswordResetUseCase(users out.PasswordResetRepository, mailer out.PasswordResetMailer, siteURL string) *PasswordResetUseCase {
	return &PasswordResetUseCase{
		users: users, mailer: mailer, siteURL: strings.TrimRight(siteURL, "/"),
		now: time.Now, async: func(f func()) { go f() },
	}
}

// Request manda el enlace al correo si pertenece a una cuenta activa. Nunca
// revela si el correo existe: correos desconocidos, staff desactivado o pedidos
// dentro del minuto de espera terminan igual, sin error y sin enviar nada.
func (uc *PasswordResetUseCase) Request(ctx context.Context, email string) error {
	email = strings.TrimSpace(email)
	if err := validateEmail(email); err != nil {
		return err
	}
	user, err := uc.users.FindByEmail(ctx, email)
	if errors.Is(err, auth.ErrUserNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !user.IsActive() {
		return nil
	}
	// El token vigente se emitió TTL antes de su vencimiento.
	if !user.PasswordResetExpiresAt.IsZero() &&
		uc.now().Sub(user.PasswordResetExpiresAt.Add(-auth.PasswordResetTTL)) < resendCooldown {
		return nil
	}

	token, err := newToken()
	if err != nil {
		return err
	}
	if err := uc.users.SetPasswordResetToken(ctx, user.ID, hashToken(token), uc.now().Add(auth.PasswordResetTTL)); err != nil {
		return err
	}
	// El envío va en segundo plano para que el tiempo de respuesta no delate si
	// la cuenta existe.
	link := uc.siteURL + "/restablecer-contrasena?token=" + url.QueryEscape(token)
	uc.async(func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		if err := uc.mailer.SendPasswordReset(ctx, user.Email, user.FirstName, link); err != nil {
			slog.Error("restablecer contraseña: envío fallido", slog.String("user_id", user.ID), slog.Any("error", err))
		}
	})
	return nil
}

// Validate indica si el token del enlace sigue sirviendo, para que el frontend
// muestre el formulario o un aviso de enlace vencido antes de pedir la clave.
func (uc *PasswordResetUseCase) Validate(ctx context.Context, token string) error {
	token = cleanToken(token)
	if token == "" {
		return auth.ErrInvalidResetToken
	}
	user, err := uc.users.FindByPasswordResetToken(ctx, hashToken(token))
	if errors.Is(err, auth.ErrUserNotFound) {
		return auth.ErrInvalidResetToken
	}
	if err != nil {
		return err
	}
	if !uc.now().Before(user.PasswordResetExpiresAt) || !user.IsActive() {
		return auth.ErrInvalidResetToken
	}
	return nil
}

// Reset cambia la contraseña con el token del enlace y lo gasta.
func (uc *PasswordResetUseCase) Reset(ctx context.Context, token, password string) error {
	token = cleanToken(token)
	if token == "" {
		return auth.ErrInvalidResetToken
	}
	if len(password) < 6 {
		return ErrPasswordTooShort
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	err = uc.users.ConsumePasswordResetToken(ctx, hashToken(token), string(hash), uc.now())
	if errors.Is(err, auth.ErrUserNotFound) {
		return auth.ErrInvalidResetToken
	}
	return err
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
