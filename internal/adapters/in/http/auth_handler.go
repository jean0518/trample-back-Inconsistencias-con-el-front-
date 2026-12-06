package http

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	appAuth "trample-back/internal/application/auth"
	"trample-back/internal/domain/auth"
)

type AuthHandler struct {
	register      *appAuth.RegisterUseCase
	login         *appAuth.LoginUseCase
	verifyEmail   *appAuth.VerifyEmailUseCase
	passwordReset *appAuth.PasswordResetUseCase
	updatePhone   *appAuth.UpdatePhoneUseCase
	secureCookie  bool
}

type authUserResponse struct {
	ID          string   `json:"id"`
	FirstName   string   `json:"first_name"`
	LastName    string   `json:"last_name"`
	Email       string   `json:"email"`
	Phone       string   `json:"phone"`
	Role        string   `json:"role"`
	Permissions []string `json:"permissions"`
	// EmailVerified es false hasta que el cliente abre el enlace del correo.
	EmailVerified bool `json:"email_verified"`
	// IsDirectAdmin permite acciones críticas (p. ej. borrar juegos) solo a
	// los administradores originales, no a los creados desde el panel.
	IsDirectAdmin bool `json:"is_direct_admin"`
}

func newAuthUserResponse(u auth.User) authUserResponse {
	perms := u.Permissions
	if perms == nil {
		perms = []string{}
	}
	return authUserResponse{
		ID:            u.ID,
		FirstName:     u.FirstName,
		LastName:      u.LastName,
		Email:         u.Email,
		Phone:         u.Phone,
		Role:          u.Role,
		Permissions:   perms,
		EmailVerified: u.EmailVerified,
		IsDirectAdmin: u.IsDirectAdmin,
	}
}

func NewAuthHandler(register *appAuth.RegisterUseCase, login *appAuth.LoginUseCase, verifyEmail *appAuth.VerifyEmailUseCase, passwordReset *appAuth.PasswordResetUseCase, updatePhone *appAuth.UpdatePhoneUseCase, secureCookie bool) *AuthHandler {
	return &AuthHandler{register: register, login: login, verifyEmail: verifyEmail, passwordReset: passwordReset, updatePhone: updatePhone, secureCookie: secureCookie}
}

func (h *AuthHandler) setAuthCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     AuthCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.secureCookie,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int((24 * time.Hour).Seconds()),
	})
}

func clearAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     AuthCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
}

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Email     string `json:"email"`
		Phone     string `json:"phone"`
		Password  string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "body JSON inválido"})
		return
	}

	user, err := h.register.Execute(r.Context(), appAuth.RegisterInput{
		FirstName: body.FirstName,
		LastName:  body.LastName,
		Email:     body.Email,
		Phone:     body.Phone,
		Password:  body.Password,
	})
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrEmailTaken):
			JSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		case errors.Is(err, appAuth.ErrPasswordTooShort),
			errors.Is(err, appAuth.ErrInvalidEmail),
			errors.Is(err, appAuth.ErrInvalidName),
			errors.Is(err, appAuth.ErrInvalidPhone):
			JSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		default:
			JSON(w, http.StatusInternalServerError, map[string]string{"error": "error interno del servidor"})
		}
		return
	}

	token, err := h.login.IssueToken(r.Context(), user)
	if err != nil {
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "no se pudo emitir el token"})
		return
	}

	h.setAuthCookie(w, token)
	JSON(w, http.StatusCreated, map[string]any{
		"token": token,
		"user":  newAuthUserResponse(user),
	})
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "body JSON inválido"})
		return
	}

	result, err := h.login.Execute(r.Context(), appAuth.LoginInput{
		Email:    body.Email,
		Password: body.Password,
	})
	if err != nil {
		JSON(w, http.StatusUnauthorized, map[string]string{"error": "credenciales inválidas"})
		return
	}

	h.setAuthCookie(w, result.Token)
	JSON(w, http.StatusOK, map[string]any{
		"token": result.Token,
		"user":  newAuthUserResponse(result.User),
	})
}

// Me devuelve los datos del usuario autenticado (leyendo del contexto del JWT en cookie).
func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	authUser, ok := AuthFromContext(r.Context())
	if !ok {
		Error(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	perms := authUser.Permissions
	if perms == nil {
		perms = []string{}
	}
	// El JWT no sabe si el correo se verificó o si el teléfono cambió después
	// de emitirse: ambos se leen de la BD.
	if u, err := h.login.CurrentUser(r.Context(), authUser.ID); err == nil {
		JSON(w, http.StatusOK, newAuthUserResponse(u))
		return
	}
	JSON(w, http.StatusOK, authUserResponse{
		ID:            authUser.ID,
		FirstName:     authUser.FirstName,
		LastName:      authUser.LastName,
		Email:         authUser.Email,
		Role:          authUser.Role,
		Permissions:   perms,
		EmailVerified: false,
		IsDirectAdmin: authUser.IsDirectAdmin,
	})
}

// UpdatePhone registra el teléfono de contacto del cliente autenticado.
func (h *AuthHandler) UpdatePhone(w http.ResponseWriter, r *http.Request) {
	authUser, ok := AuthFromContext(r.Context())
	if !ok {
		Error(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var body struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		Error(w, http.StatusBadRequest, "body JSON inválido")
		return
	}
	user, err := h.updatePhone.Execute(r.Context(), authUser.ID, body.Phone)
	if err != nil {
		if errors.Is(err, appAuth.ErrInvalidPhone) {
			Error(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		Error(w, http.StatusInternalServerError, "error interno del servidor")
		return
	}
	JSON(w, http.StatusOK, newAuthUserResponse(user))
}

// VerifyEmail confirma el correo con el token del enlace (`?token=`). Es público:
// el enlace se abre desde el correo, quizá sin sesión iniciada.
func (h *AuthHandler) VerifyEmail(w http.ResponseWriter, r *http.Request) {
	err := h.verifyEmail.Verify(r.Context(), r.URL.Query().Get("token"))
	switch {
	case err == nil:
		JSON(w, http.StatusOK, map[string]string{"message": "correo verificado"})
	case errors.Is(err, auth.ErrInvalidVerifyToken):
		JSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "error interno del servidor"})
	}
}

// ResendVerification reenvía el correo de verificación al usuario con sesión.
func (h *AuthHandler) ResendVerification(w http.ResponseWriter, r *http.Request) {
	authUser, ok := AuthFromContext(r.Context())
	if !ok {
		Error(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	err := h.verifyEmail.Resend(r.Context(), authUser.ID)
	switch {
	case err == nil:
		JSON(w, http.StatusAccepted, map[string]string{"message": "te enviamos un correo de verificación"})
	case errors.Is(err, appAuth.ErrVerifyTooSoon):
		JSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
	default:
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "error interno del servidor"})
	}
}

// ForgotPassword manda el enlace para restablecer la contraseña. Responde lo
// mismo exista o no la cuenta, para no revelar qué correos están registrados.
func (h *AuthHandler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "body JSON inválido"})
		return
	}
	err := h.passwordReset.Request(r.Context(), body.Email)
	switch {
	case err == nil:
		JSON(w, http.StatusAccepted, map[string]string{"message": "si el correo está registrado, te enviamos un enlace para restablecer tu contraseña"})
	case errors.Is(err, appAuth.ErrInvalidEmail):
		JSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	default:
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "error interno del servidor"})
	}
}

// ValidateResetToken indica si el enlace (`?token=`) sigue vigente, para mostrar
// el formulario o el aviso de enlace vencido.
func (h *AuthHandler) ValidateResetToken(w http.ResponseWriter, r *http.Request) {
	err := h.passwordReset.Validate(r.Context(), r.URL.Query().Get("token"))
	switch {
	case err == nil:
		JSON(w, http.StatusOK, map[string]bool{"valid": true})
	case errors.Is(err, auth.ErrInvalidResetToken):
		JSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "error interno del servidor"})
	}
}

// ResetPassword cambia la contraseña con el token del enlace. No inicia sesión:
// el frontend lleva al login con la contraseña nueva.
func (h *AuthHandler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "body JSON inválido"})
		return
	}
	err := h.passwordReset.Reset(r.Context(), body.Token, body.Password)
	switch {
	case err == nil:
		JSON(w, http.StatusOK, map[string]string{"message": "contraseña actualizada"})
	case errors.Is(err, auth.ErrInvalidResetToken):
		JSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, appAuth.ErrPasswordTooShort):
		JSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	default:
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "error interno del servidor"})
	}
}

// Logout borra la cookie de sesión.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	clearAuthCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
