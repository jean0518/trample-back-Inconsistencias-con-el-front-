package out

import (
	"context"

	"trample-back/internal/domain/catalog"
)

// CardImageRepository guarda los frontales de carta subidos como archivo en el
// almacenamiento externo y deja card_images.small_url apuntando a su URL.
type CardImageRepository interface {
	// Store sube los bytes al almacenamiento y deja la fila de card_images
	// apuntando a la URL pública. Devuelve esa misma URL.
	//
	// cardID y no variantID a propósito: card_images admite exactamente uno de
	// los dos (lo impone un CHECK), y el catálogo solo resuelve la imagen por
	// card_id. Guardarla por variante la volvería invisible.
	Store(ctx context.Context, cardID int64, upload catalog.ImageUpload) (string, error)
	// Link deja la fila de card_images apuntando a una URL externa, sin bytes
	// en la base. Es el camino del alta manual cuando el staff pega la URL del
	// frontal en vez de subir un archivo: sin esto, la URL se validaba y se
	// devolvía en la respuesta pero la carta se quedaba sin imagen.
	Link(ctx context.Context, cardID int64, externalURL string) error
}
