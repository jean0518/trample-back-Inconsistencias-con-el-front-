package product

import (
	"context"

	"trample-back/internal/domain/product"
	"trample-back/internal/ports/out"
)

// CartUseCase es el carrito persistente de productos. Las cartas tienen su
// propio carrito y el front junta los dos.
type CartUseCase struct {
	repo out.ProductReservationRepository
}

// NewCartUseCase construye el caso de uso.
func NewCartUseCase(repo out.ProductReservationRepository) *CartUseCase {
	return &CartUseCase{repo: repo}
}

// Add agrega N unidades. Si el usuario ya tiene una línea activa del producto,
// la incrementa. Un producto agotado devuelve product.ErrInsufficientStock.
func (uc *CartUseCase) Add(ctx context.Context, in product.ReserveInput) (product.Reservation, error) {
	if in.UserID == "" || in.ProductID <= 0 || in.Quantity <= 0 {
		return product.Reservation{}, product.ErrNotFound
	}
	return uc.repo.Reserve(ctx, in, 0)
}

// List devuelve el carrito de productos del usuario.
func (uc *CartUseCase) List(ctx context.Context, userID string) ([]product.Reservation, error) {
	items, err := uc.repo.ListActiveByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []product.Reservation{}
	}
	return items, nil
}

// UpdateQuantity cambia la cantidad de una línea del carrito. Para quitar la
// línea está Remove.
func (uc *CartUseCase) UpdateQuantity(ctx context.Context, userID string, id int64, quantity int) (product.Reservation, error) {
	if quantity < 1 {
		return product.Reservation{}, product.ErrInvalidQuantity
	}
	return uc.repo.UpdateQuantity(ctx, userID, id, quantity)
}

// Remove quita una línea del carrito del usuario.
func (uc *CartUseCase) Remove(ctx context.Context, userID string, id int64) error {
	return uc.repo.Remove(ctx, userID, id)
}
