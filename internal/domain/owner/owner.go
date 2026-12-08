package owner

import "errors"

var ErrNotFound = errors.New("propietario no encontrado")

type Owner struct {
	ID        int64
	Name      string
	Phone     string
	Email     string
	IsDefault bool
	// Saldo generado por las cartas de este propietario en ventas pagadas.
	SoldOrders int
	SoldUnits  int
	SoldTotal  int64
}

type CreateInput struct {
	Name      string
	Phone     string
	Email     string
	IsDefault bool
}

type UpdateInput struct {
	Name  string
	Phone string
	Email string
}
