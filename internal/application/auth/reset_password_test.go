package auth

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"trample-back/internal/domain/auth"

	"golang.org/x/crypto/bcrypt"
)

type fakeResetUsers struct {
	fakeUsers
	resetHash map[string]string // userID → hash del token
}

func (f *fakeResetUsers) FindByPasswordResetToken(_ context.Context, hash string) (auth.User, error) {
	for id, h := range f.resetHash {
		if h == hash {
			return *f.users[id], nil
		}
	}
	return auth.User{}, auth.ErrUserNotFound
}
func (f *fakeResetUsers) SetPasswordResetToken(_ context.Context, id, hash string, exp time.Time) error {
	f.resetHash[id] = hash
	f.users[id].PasswordResetExpiresAt = exp
	return nil
}
func (f *fakeResetUsers) ConsumePasswordResetToken(_ context.Context, hash, pw string, now time.Time) error {
	for id, h := range f.resetHash {
		if h == hash && now.Before(f.users[id].PasswordResetExpiresAt) {
			u := f.users[id]
			u.Password, u.EmailVerified, u.PasswordResetExpiresAt = pw, true, time.Time{}
			delete(f.resetHash, id)
			return nil
		}
	}
	return auth.ErrUserNotFound
}

func (m *fakeMailer) SendPasswordReset(_ context.Context, to, name, url string) error {
	m.sent = append(m.sent, sentMail{to, name, url})
	return m.err
}

func newResetter(t *testing.T) (*PasswordResetUseCase, *fakeResetUsers, *fakeMailer, *time.Time) {
	t.Helper()
	users := &fakeResetUsers{fakeUsers: fakeUsers{users: map[string]*auth.User{}}, resetHash: map[string]string{}}
	mailer := &fakeMailer{}
	now := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	uc := NewPasswordResetUseCase(users, mailer, "https://tramplestore.com/")
	uc.now = func() time.Time { return now }
	uc.async = func(f func()) { f() }
	return uc, users, mailer, &now
}

// tokenFrom saca el token en claro del enlace enviado.
func tokenFrom(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || !strings.HasPrefix(link, "https://tramplestore.com/restablecer-contrasena?token=") {
		t.Fatalf("enlace inesperado: %q", link)
	}
	return u.Query().Get("token")
}

func TestRequestEnviaEnlaceYGuardaSoloElHash(t *testing.T) {
	uc, users, mailer, _ := newResetter(t)
	u, _ := users.Create(context.Background(), auth.User{Email: "ana@x.co", FirstName: "Ana"})

	if err := uc.Request(context.Background(), " ana@x.co "); err != nil {
		t.Fatal(err)
	}
	if len(mailer.sent) != 1 || mailer.sent[0].to != "ana@x.co" || mailer.sent[0].name != "Ana" {
		t.Fatalf("correo inesperado: %+v", mailer.sent)
	}
	token := tokenFrom(t, mailer.sent[0].url)
	if stored := users.resetHash[u.ID]; stored == "" || stored == token || stored != hashToken(token) {
		t.Errorf("debe guardarse el hash del token, no el token: %q", stored)
	}
}

func TestRequestNoRevelaSiLaCuentaExiste(t *testing.T) {
	uc, users, mailer, _ := newResetter(t)
	users.Create(context.Background(), auth.User{Email: "staff@x.co", Status: auth.StatusInactive})

	for _, email := range []string{"nadie@x.co", "staff@x.co"} {
		if err := uc.Request(context.Background(), email); err != nil {
			t.Errorf("Request(%q) = %v", email, err)
		}
	}
	if len(mailer.sent) != 0 {
		t.Errorf("no debe enviar correos: %+v", mailer.sent)
	}
	if err := uc.Request(context.Background(), "no-es-correo"); !errors.Is(err, ErrInvalidEmail) {
		t.Errorf("correo inválido: err = %v", err)
	}
}

func TestRequestRespetaElMinutoDeEspera(t *testing.T) {
	uc, users, mailer, now := newResetter(t)
	users.Create(context.Background(), auth.User{Email: "ana@x.co"})

	uc.Request(context.Background(), "ana@x.co")
	if err := uc.Request(context.Background(), "ana@x.co"); err != nil || len(mailer.sent) != 1 {
		t.Fatalf("pedido inmediato: err=%v enviados=%d", err, len(mailer.sent))
	}
	*now = now.Add(61 * time.Second)
	uc.Request(context.Background(), "ana@x.co")
	if len(mailer.sent) != 2 || mailer.sent[0].url == mailer.sent[1].url {
		t.Fatalf("tras la espera debe enviar un enlace nuevo: %+v", mailer.sent)
	}
	// Solo el último enlace sirve.
	if err := uc.Validate(context.Background(), tokenFrom(t, mailer.sent[0].url)); !errors.Is(err, auth.ErrInvalidResetToken) {
		t.Errorf("enlace viejo: err = %v", err)
	}
}

func TestResetCambiaLaContrasenaYGastaElToken(t *testing.T) {
	uc, users, mailer, _ := newResetter(t)
	u, _ := users.Create(context.Background(), auth.User{Email: "ana@x.co"})
	uc.Request(context.Background(), "ana@x.co")
	token := tokenFrom(t, mailer.sent[0].url)

	if err := uc.Validate(context.Background(), token); err != nil {
		t.Fatalf("token recién emitido: %v", err)
	}
	if err := uc.Reset(context.Background(), token, "corta"); !errors.Is(err, ErrPasswordTooShort) {
		t.Errorf("contraseña corta: err = %v", err)
	}
	if err := uc.Reset(context.Background(), token, "nueva-clave"); err != nil {
		t.Fatal(err)
	}
	got := users.users[u.ID]
	if bcrypt.CompareHashAndPassword([]byte(got.Password), []byte("nueva-clave")) != nil {
		t.Error("la contraseña no cambió")
	}
	if !got.EmailVerified {
		t.Error("abrir el enlace debe verificar el correo")
	}
	if err := uc.Reset(context.Background(), token, "otra-clave"); !errors.Is(err, auth.ErrInvalidResetToken) {
		t.Errorf("token reutilizado: err = %v", err)
	}
}

func TestResetRechazaTokenVacioDesconocidoOExpirado(t *testing.T) {
	uc, users, mailer, now := newResetter(t)
	users.Create(context.Background(), auth.User{Email: "ana@x.co"})
	uc.Request(context.Background(), "ana@x.co")
	token := tokenFrom(t, mailer.sent[0].url)

	for _, bad := range []string{"", "  ", "no-existe"} {
		if err := uc.Validate(context.Background(), bad); !errors.Is(err, auth.ErrInvalidResetToken) {
			t.Errorf("Validate(%q) = %v", bad, err)
		}
		if err := uc.Reset(context.Background(), bad, "nueva-clave"); !errors.Is(err, auth.ErrInvalidResetToken) {
			t.Errorf("Reset(%q) = %v", bad, err)
		}
	}
	*now = now.Add(auth.PasswordResetTTL)
	if err := uc.Validate(context.Background(), token); !errors.Is(err, auth.ErrInvalidResetToken) {
		t.Errorf("Validate expirado: err = %v", err)
	}
	if err := uc.Reset(context.Background(), token, "nueva-clave"); !errors.Is(err, auth.ErrInvalidResetToken) {
		t.Errorf("Reset expirado: err = %v", err)
	}
}

func TestResetIgnoraEspaciosDentroDelToken(t *testing.T) {
	uc, users, mailer, _ := newResetter(t)
	users.Create(context.Background(), auth.User{Email: "ana@x.co"})
	uc.Request(context.Background(), "ana@x.co")
	token := tokenFrom(t, mailer.sent[0].url)
	// Así llega cuando el cliente de correo parte el enlace al copiarlo.
	broken := token[:25] + " " + token[25:40] + "\n" + token[40:]

	if err := uc.Validate(context.Background(), broken); err != nil {
		t.Fatalf("Validate con espacios: %v", err)
	}
	if err := uc.Reset(context.Background(), broken, "nueva-clave"); err != nil {
		t.Fatalf("Reset con espacios: %v", err)
	}
}
