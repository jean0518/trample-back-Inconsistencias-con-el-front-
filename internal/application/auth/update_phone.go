package auth

import (
	"context"
	"strings"

	"trample-back/internal/domain/auth"
	"trample-back/internal/ports/out"
)

// UpdatePhoneUseCase guarda el teléfono de contacto de un usuario autenticado.
type UpdatePhoneUseCase struct {
	users out.UserRepository
}

func NewUpdatePhoneUseCase(users out.UserRepository) *UpdatePhoneUseCase {
	return &UpdatePhoneUseCase{users: users}
}

func (uc *UpdatePhoneUseCase) Execute(ctx context.Context, userID, phone string) (auth.User, error) {
	phone = strings.TrimSpace(phone)
	if err := validatePhone(phone); err != nil {
		return auth.User{}, err
	}
	if err := uc.users.UpdatePhone(ctx, userID, phone); err != nil {
		return auth.User{}, err
	}
	return uc.users.FindByID(ctx, userID)
}
