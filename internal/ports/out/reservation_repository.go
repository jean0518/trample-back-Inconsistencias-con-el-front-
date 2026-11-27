package out

import (
	"context"
	"trample-back/internal/domain/reservation"
)

// ReservationRepository gestiona el stock temporal (5 min) que se descuenta
// del inventario al agregar una carta al carrito y se restaura si el cliente
// abandona o expira.
type ReservationRepository interface {
	// Reserve crea (o incrementa) la reserva activa del usuario sin descontar
	// el inventario; el listing se consume solo al confirmarse la venta. Si el
	// stock comprable (quantity - reservas activas) no alcanza, devuelve
	// reservation.ErrInsufficientStock.
	Reserve(ctx context.Context, input reservation.ReserveInput, durationMinutes int) (reservation.Reservation, error)
	// ListActiveByUser devuelve las reservas activas del usuario.
	ListActiveByUser(ctx context.Context, userID string) ([]reservation.Reservation, error)
	// ListActiveByUserAndIDs devuelve reservas activas de un usuario
	// filtrando por ids. Se usa al confirmar la venta.
	ListActiveByUserAndIDs(ctx context.Context, userID string, ids []int64) ([]reservation.Reservation, error)
	// ExpandCartItemIDs convierte los ids ancla del carrito (un ítem agrupado
	// puede surtirse de varios listings) en todas las líneas reales que lo
	// componen. El checkout trabaja por línea para descontar cada listing.
	ExpandCartItemIDs(ctx context.Context, userID string, ids []int64) ([]int64, error)
	// Confirm marca las reservas indicadas del usuario como 'confirmed'.
	Confirm(ctx context.Context, userID string, ids []int64) error
	// ExtendExpiry renueva la ventana de las reservas activas indicadas del
	// usuario a `minutes` a partir de ahora. Se usa al pasar al pago con Bold:
	// la reserva del carrito (5 min) se convierte en una retención de 30 min
	// mientras el cliente paga en la pasarela. Devuelve reservation.ErrNotFound
	// si alguna reserva indicada ya no está activa.
	ExtendExpiry(ctx context.Context, userID string, ids []int64, minutes int) error
	// Remove libera una reserva activa del usuario (el stock queda disponible
	// de nuevo para otros clientes; el inventario no se modifica). Devuelve
	// reservation.ErrNotFound si la reserva no existe, no pertenece al usuario
	// o no está activa.
	Remove(ctx context.Context, userID string, id int64) error
	// UpdateQuantity fija la cantidad de una reserva activa y vigente del
	// usuario, conservando su expires_at. Para subir valida contra el stock
	// comprable sumando lo que la propia reserva ya aparta. Devuelve
	// reservation.ErrNotFound si no existe, no es suya o venció;
	// reservation.ErrCheckoutInProgress si está en un pago abierto; y
	// reservation.ErrInsufficientStock si no alcanza.
	UpdateQuantity(ctx context.Context, userID string, id int64, quantity int) (reservation.Reservation, error)
	// ReleaseExpired libera todas las reservas 'active' ya vencidas para que
	// su stock vuelva a estar disponible. Devuelve la cantidad de reservas
	// liberadas.
	ReleaseExpired(ctx context.Context) (int64, error)
	// FindListingForReserve devuelve el listing activo más adecuado para
	// reservar de una carta/idioma, opcionalmente filtrando por acabado
	// (variantName).
	FindListingForReserve(ctx context.Context, cardID int64, language, variantName string) (reservation.ListingInfo, error)
	// ListReservationLogs devuelve el historial de reservas de cartas y de
	// productos (más recientes primero) con filtros, y el total sin paginar. Se
	// usa en el panel admin.
	ListReservationLogs(ctx context.Context, f reservation.LogFilter) ([]reservation.ReservationLog, int, error)
}
