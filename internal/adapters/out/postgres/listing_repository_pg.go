package postgres

import (
	"context"
	"errors"
	"fmt"
	"trample-back/internal/domain/listing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ListingRepository struct {
	db *pgxpool.Pool
}

func NewListingRepository(db *pgxpool.Pool) *ListingRepository {
	return &ListingRepository{db: db}
}

// inventoryListingSelect reúne las columnas de un listing legible para el inventario
// (JOINs con cards/expansions/owners/users). Las columnas se deben escanear en
// el mismo orden que scanListingRows.
const inventoryListingSelect = `
	SELECT
		il.id, il.seller_id, il.variant_id, il.owner_id,
		g.name AS game_name,
		g.code AS game_code,
		c.id AS card_id, c.external_id AS card_external_id, c.number AS card_number,
		c.name AS card_name,
		COALESCE(
			(SELECT vi.small_url FROM card_images vi WHERE vi.variant_id = cv.id AND vi.small_url <> '' LIMIT 1),
			(SELECT ci.small_url FROM card_images ci WHERE ci.card_id = c.id AND ci.small_url <> '' LIMIT 1),
			''
		) AS card_image,
		e.name AS expansion_name,
		cv.variant_name,
		COALESCE(o.name, 'trampleStore') AS owner_name,
		COALESCE(u.first_name || ' ' || u.last_name, '') AS seller_name,
		il.quantity, il.price_usd, il.price_cop,
		il.status, il.language, il.created_at, il.updated_at
	FROM inventory_listings il
	JOIN card_variants cv ON cv.id = il.variant_id
	JOIN cards c ON c.id = cv.card_id
	JOIN expansions e ON e.id = c.expansion_id
	JOIN games g ON g.id = e.game_id
	LEFT JOIN owners o ON o.id = il.owner_id
	LEFT JOIN users u ON u.id = il.seller_id
`

func scanListingRows(rows pgx.Rows) ([]listing.Listing, error) {
	var listings []listing.Listing
	for rows.Next() {
		var l listing.Listing
		if err := rows.Scan(
			&l.ID, &l.SellerID, &l.VariantID, &l.OwnerID,
			&l.GameName, &l.GameCode,
			&l.CardID, &l.ExternalID, &l.CardNumber,
			&l.CardName, &l.CardImage, &l.ExpansionName, &l.VariantName,
			&l.OwnerName, &l.SellerName,
			&l.Quantity, &l.PriceUSD, &l.PriceCOP,
			&l.Status, &l.Language, &l.CreatedAt, &l.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("escanear listing: %w", err)
		}
		listings = append(listings, l)
	}
	return listings, rows.Err()
}

func (r *ListingRepository) Create(ctx context.Context, input listing.CreateInput) (listing.Listing, error) {
	var l listing.Listing
	err := r.db.QueryRow(ctx, `
		INSERT INTO inventory_listings (seller_id, variant_id, owner_id, quantity, price_usd, price_cop, language)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, seller_id, variant_id, owner_id, quantity, price_usd, price_cop, status, language, created_at, updated_at,
			COALESCE((SELECT u.first_name || ' ' || u.last_name FROM users u WHERE u.id = inventory_listings.seller_id), '') AS seller_name
	`, input.SellerID, input.VariantID, input.OwnerID, input.Quantity, input.PriceUSD, input.PriceCOP, input.Language,
	).Scan(
		&l.ID, &l.SellerID, &l.VariantID, &l.OwnerID,
		&l.Quantity, &l.PriceUSD, &l.PriceCOP, &l.Status, &l.Language,
		&l.CreatedAt, &l.UpdatedAt, &l.SellerName,
	)
	if err != nil {
		return listing.Listing{}, fmt.Errorf("crear listing: %w", err)
	}
	return l, nil
}

func (r *ListingRepository) ListBySeller(ctx context.Context, sellerID string, limit, offset int) ([]listing.Listing, error) {
	rows, err := r.db.Query(ctx, `
		`+inventoryListingSelect+`
		WHERE il.seller_id = $1
		ORDER BY il.created_at DESC
		LIMIT $2 OFFSET $3
	`, sellerID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("listar inventory_listings: %w", err)
	}
	defer rows.Close()

	return scanListingRows(rows)
}

func (r *ListingRepository) ListAll(ctx context.Context, limit, offset int) ([]listing.Listing, error) {
	rows, err := r.db.Query(ctx, `
		`+inventoryListingSelect+`
		ORDER BY il.created_at DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("listar inventory_listings general: %w", err)
	}
	defer rows.Close()

	return scanListingRows(rows)
}

// UpdateQuantity cambia la cantidad y ajusta el estado automáticamente:
// quantity 0 ⇒ 'inactive'; quantity > 0 reactiva un listing 'inactive'.
// Los listings solo manejan los estados 'active' o 'inactive'.
// El filtro por seller_id se omite cuando input.AllSellers es true.
func (r *ListingRepository) UpdateQuantity(ctx context.Context, input listing.UpdateStockInput) (listing.Listing, error) {
	var l listing.Listing
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		// Se bloquea la fila para comparar con lo que había antes de cambiarla.
		var oldQty int
		err := tx.QueryRow(ctx, `
			SELECT quantity FROM inventory_listings
			WHERE id = $1 AND ($2 OR seller_id = $3) FOR UPDATE
		`, input.ID, input.AllSellers, input.SellerID).Scan(&oldQty)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			UPDATE inventory_listings
			SET quantity = $2,
			    status = CASE
			        WHEN $2 = 0 THEN 'inactive'
			        WHEN status = 'inactive' THEN 'active'
			        ELSE status
			    END,
			    updated_at = now()
			WHERE id = $1
			RETURNING id, seller_id, variant_id, owner_id, quantity, price_usd, price_cop, status, language, created_at, updated_at,
				COALESCE((SELECT u.first_name || ' ' || u.last_name FROM users u WHERE u.id = inventory_listings.seller_id), '') AS seller_name
		`, input.ID, input.Quantity,
		).Scan(
			&l.ID, &l.SellerID, &l.VariantID, &l.OwnerID,
			&l.Quantity, &l.PriceUSD, &l.PriceCOP, &l.Status, &l.Language,
			&l.CreatedAt, &l.UpdatedAt, &l.SellerName,
		)
		if err != nil {
			return err
		}
		return closeCheckoutsIfStockBelowReservedTx(ctx, tx, l.ID, l.Quantity)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return listing.Listing{}, fmt.Errorf("listing %d: %w", input.ID, listing.ErrNotFound)
		}
		return listing.Listing{}, fmt.Errorf("actualizar cantidad del listing %d: %w", input.ID, err)
	}
	return l, nil
}

// FindBySellerAndVariantLanguageOwner devuelve el listing vigente (active o
// inactive) del vendedor para una variante con el mismo idioma y propietario.
// Se usa al importar para decidir si sumar stock o crear un listing nuevo.
func (r *ListingRepository) FindBySellerAndVariantLanguageOwner(ctx context.Context, sellerID string, variantID int64, language string, ownerID int64) (listing.Listing, error) {
	var l listing.Listing
	err := r.db.QueryRow(ctx, `
		SELECT id, seller_id, variant_id, owner_id, quantity, price_usd, price_cop, status, language, created_at, updated_at
		FROM inventory_listings
		WHERE seller_id = $1 AND variant_id = $2 AND language = $3 AND owner_id = $4
		ORDER BY updated_at DESC
		LIMIT 1
	`, sellerID, variantID, language, ownerID,
	).Scan(
		&l.ID, &l.SellerID, &l.VariantID, &l.OwnerID,
		&l.Quantity, &l.PriceUSD, &l.PriceCOP, &l.Status, &l.Language,
		&l.CreatedAt, &l.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return listing.Listing{}, listing.ErrNotFound
		}
		return listing.Listing{}, fmt.Errorf("buscar listing por variante/idioma/owner: %w", err)
	}
	return l, nil
}

// AddQuantity suma cantidad al listing y reactiva un 'inactive'
// (la cantidad a sumar siempre es > 0).
func (r *ListingRepository) AddQuantity(ctx context.Context, input listing.UpdateStockInput) (listing.Listing, error) {
	var l listing.Listing
	err := r.db.QueryRow(ctx, `
		UPDATE inventory_listings
		SET quantity = quantity + $3,
		    status = CASE WHEN status = 'inactive' THEN 'active' ELSE status END,
		    updated_at = now()
		WHERE id = $1 AND seller_id = $2
		RETURNING id, seller_id, variant_id, owner_id, quantity, price_usd, price_cop, status, language, created_at, updated_at,
			COALESCE((SELECT u.first_name || ' ' || u.last_name FROM users u WHERE u.id = inventory_listings.seller_id), '') AS seller_name
	`, input.ID, input.SellerID, input.Quantity,
	).Scan(
		&l.ID, &l.SellerID, &l.VariantID, &l.OwnerID,
		&l.Quantity, &l.PriceUSD, &l.PriceCOP, &l.Status, &l.Language,
		&l.CreatedAt, &l.UpdatedAt, &l.SellerName,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return listing.Listing{}, fmt.Errorf("listing %d: %w", input.ID, listing.ErrNotFound)
		}
		return listing.Listing{}, fmt.Errorf("sumar stock del listing %d: %w", input.ID, err)
	}
	return l, nil
}

func (r *ListingRepository) Edit(ctx context.Context, input listing.EditInput) (listing.Listing, error) {
	var l listing.Listing
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var (
			oldPrice float64
			oldLang  string
		)
		err := tx.QueryRow(ctx, `
			SELECT price_cop, language FROM inventory_listings
			WHERE id = $1 AND ($2 OR seller_id = $3) FOR UPDATE
		`, input.ID, input.AllSellers, input.SellerID).Scan(&oldPrice, &oldLang)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			UPDATE inventory_listings
			SET quantity  = $2,
			    price_usd = $3,
			    price_cop = $4,
			    language  = $5,
			    owner_id  = $6,
			    status = CASE
			        WHEN $2 = 0 THEN 'inactive'
			        WHEN status = 'inactive' THEN 'active'
			        ELSE status
			    END,
			    updated_at = now()
			WHERE id = $1
			RETURNING id, seller_id, variant_id, owner_id, quantity, price_usd, price_cop, status, language, created_at, updated_at,
				COALESCE((SELECT u.first_name || ' ' || u.last_name FROM users u WHERE u.id = inventory_listings.seller_id), '') AS seller_name
		`, input.ID, input.Quantity, input.PriceUSD, input.PriceCOP, input.Language, input.OwnerID,
		).Scan(
			&l.ID, &l.SellerID, &l.VariantID, &l.OwnerID,
			&l.Quantity, &l.PriceUSD, &l.PriceCOP, &l.Status, &l.Language,
			&l.CreatedAt, &l.UpdatedAt, &l.SellerName,
		)
		if err != nil {
			return err
		}
		// Un cambio de precio o de idioma deja desactualizado lo que Bold iba a
		// cobrar; uno de cantidad, solo si el stock ya no cubre las reservas.
		if l.PriceCOP != oldPrice || l.Language != oldLang {
			return closeCheckoutsOfListingTx(ctx, tx, l.ID)
		}
		return closeCheckoutsIfStockBelowReservedTx(ctx, tx, l.ID, l.Quantity)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return listing.Listing{}, fmt.Errorf("listing %d: %w", input.ID, listing.ErrNotFound)
		}
		return listing.Listing{}, fmt.Errorf("editar listing %d: %w", input.ID, err)
	}
	return l, nil
}

func (r *ListingRepository) Delete(ctx context.Context, id int64, sellerID string, allSellers bool) error {
	tag, err := r.db.Exec(ctx, `
		DELETE FROM inventory_listings WHERE id = $1 AND ($2 OR seller_id = $3)
	`, id, allSellers, sellerID)
	if err != nil {
		return fmt.Errorf("eliminar listing: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("listing %d: %w", id, listing.ErrNotFound)
	}
	return nil
}
