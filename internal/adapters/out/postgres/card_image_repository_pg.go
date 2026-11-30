package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"trample-back/internal/domain/catalog"
	"trample-back/internal/ports/out"
)

// CardImageRepositoryPG guarda los frontales subidos como archivo y mantiene
// card_images apuntando a su URL pública. El almacenamiento externo (R2) es la
// única fuente de bytes; la base solo guarda la relación y la URL.
type CardImageRepositoryPG struct {
	db      *pgxpool.Pool
	storage out.ImageStorage
}

// NewCardImageRepositoryPG construye el repositorio sobre el pool de pgx.
func NewCardImageRepositoryPG(db *pgxpool.Pool, storage out.ImageStorage) *CardImageRepositoryPG {
	return &CardImageRepositoryPG{db: db, storage: storage}
}

// upsertImage es el enlace hacia el catálogo que comparten Store y Link: la
// imagen vive a nivel de carta (card_id informado, variant_id NULL) y no por
// variante, porque card_images tiene un CHECK que exige exactamente uno de los
// dos y el catálogo resuelve el frontal solo con WHERE card_id = c.id.
const upsertImage = `
	INSERT INTO card_images (card_id, image_type, small_url, medium_url, large_url)
	VALUES ($1, 'front', $2, $2, $2)
	ON CONFLICT (card_id, variant_id, image_type) DO UPDATE
		   SET small_url  = EXCLUDED.small_url,
		       medium_url = EXCLUDED.medium_url,
		       large_url  = EXCLUDED.large_url`

// Store sube la imagen y actualiza card_images para que el catálogo muestre el
// nuevo frontal. La subida va primero: si el UPDATE fallara, quedaría un objeto
// huérfano en el bucket (inocuo) en vez de una fila apuntando a una imagen que
// no existe.
//
// NULLS NOT DISTINCT (ver migración 013) es imprescindible en este upsert:
// como variant_id siempre es NULL en estas filas, un índice único normal no
// haría que NULL colisionara consigo mismo y el ON CONFLICT nunca encontraría
// la fila previa, de modo que cada re-subida insertaría una duplicada en vez de
// reemplazar el frontal.
func (r *CardImageRepositoryPG) Store(ctx context.Context, cardID int64, upload catalog.ImageUpload) (string, error) {
	if upload.IsEmpty() {
		return "", fmt.Errorf("la imagen está vacía")
	}
	if r.storage == nil {
		return "", fmt.Errorf("el almacenamiento de imágenes no está configurado")
	}

	publicURL, err := r.storage.Put(ctx, cardID, upload)
	if err != nil {
		return "", err
	}
	if _, err := r.db.Exec(ctx, upsertImage, cardID, publicURL); err != nil {
		return "", fmt.Errorf("no se pudo enlazar la imagen con la carta: %w", err)
	}
	return publicURL, nil
}

// Link apunta el frontal de la carta a una URL externa. No copia los bytes: la
// imagen sigue servida por su hosting y el catálogo la referencia igual que a
// las que trae Scrydex.
func (r *CardImageRepositoryPG) Link(ctx context.Context, cardID int64, externalURL string) error {
	if externalURL == "" {
		return fmt.Errorf("la URL de la imagen está vacía")
	}
	if _, err := r.db.Exec(ctx, upsertImage, cardID, externalURL); err != nil {
		return fmt.Errorf("no se pudo enlazar la imagen con la carta: %w", err)
	}
	return nil
}
