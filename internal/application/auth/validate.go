package auth

import (
	"errors"
	"net/mail"
	"strings"
)

var (
	ErrInvalidEmail     = errors.New("email inválido")
	ErrInvalidName      = errors.New("nombre y apellido son requeridos")
	ErrInvalidPhone     = errors.New("teléfono inválido")
	ErrPasswordTooShort = errors.New("la contraseña debe tener al menos 6 caracteres")
)

// validateEmail valida el formato del email y rechaza inputs con espacios
// o display-names (ej: "John <john@x.com>").
func validateEmail(email string) error {
	trimmed := strings.TrimSpace(email)
	if trimmed == "" {
		return ErrInvalidEmail
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return ErrInvalidEmail
	}
	return nil
}

// validatePhone exige un teléfono con entre 7 y 15 dígitos. Permite espacios,
// guiones, paréntesis y el prefijo +, pero no letras.
func validatePhone(phone string) error {
	trimmed := strings.TrimSpace(phone)
	if trimmed == "" {
		return ErrInvalidPhone
	}
	digits := 0
	for _, r := range trimmed {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == ' ' || r == '+' || r == '-' || r == '(' || r == ')':
		default:
			return ErrInvalidPhone
		}
	}
	if digits < 7 || digits > 15 {
		return ErrInvalidPhone
	}
	return nil
}
