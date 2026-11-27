package postgres

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"trample-back/internal/domain/reservation"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ReservationRepository struct {
	db *pgxpool.Pool
}

func NewReservationRepository(db *pgxpool.Pool) *ReservationRepository {
	return &ReservationRepository{db: db}
}

// listingRowReusable es la proyección compartida de un inventory_listings
// enriquecido con los datos de la carta para mostrar en el carrito.
type listingRow struct {
	ListingID   int64
	CardID      int64
	CardName    string
	VariantName string
	Language    string
	Quantity    int
	PriceUSD    float64
	PriceCOP    float64
	CardImage   string
}

const listingSelect = `
	SELECT
		il.id, c.id, c.name, cv.variant_name, il.language, il.quantity,
		il.price_usd, il.price_cop,
		COALESCE(
			(SELECT vi.small_url FROM card_images vi WHERE vi.variant_id = cv.id AND vi.small_url <> '' LIMIT 1),
			(SELECT ci.small_url FROM card_images ci WHERE ci.card_id = c.id AND ci.small_url <> '' LIMIT 1),
			''
		)
 FROM inventory_listings il
	JOIN card_variants cv ON cv.id = il.variant_id
	JOIN cards c ON c.id = cv.card_id
`

func scanListingRow(row pgx.Row) (listingRow, error) {
	var l listingRow
	err := row.Scan(
		&l.ListingID, &l.CardID, &l.CardName, &l.VariantName, &l.Language,
		&l.Quantity, &l.PriceUSD, &l.PriceCOP, &l.CardImage,
	)
	return l, err
}

// FindListingForReserve devuelve el listing activo con stock más adecuado
// para reservar una carta en un idioma concreto. Si variantName no viene
// vacío, solo considera listings de ese acabado (insensible a mayúsculas).
func (r *ReservationRepository) FindListingForReserve(ctx context.Context, cardID int64, language, variantName string) (reservation.ListingInfo, error) {
	query := listingSelect + `
		AND cv.card_id = $1
		AND il.language = $2
		AND il.status = 'active'
		AND il.quantity > 0
	`
	args := []any{cardID, language}
	if variantName != "" {
		query += ` AND LOWER(cv.variant_name) = LOWER($3)`
		args = append(args, variantName)
	}
	// Se elige el listing con más stock físico. El carrito no aparta unidades,
	// así que el stock de los demás clientes no condiciona la elección.
	query += `
		ORDER BY il.quantity DESC, il.id ASC
		LIMIT 1
	`
	row := r.db.QueryRow(ctx, query, args...)
	l, err := scanListingRow(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return reservation.ListingInfo{}, reservation.ErrInvalidListing
		}
		return reservation.ListingInfo{}, fmt.Errorf("buscar listing para reserva: %w", err)
	}
	return reservation.ListingInfo{
		ListingID:   l.ListingID,
		CardID:      l.CardID,
		CardName:    l.CardName,
		VariantName: l.VariantName,
		Language:    l.Language,
		Quantity:    l.Quantity,
		PriceUSD:    l.PriceUSD,
		PriceCOP:    l.PriceCOP,
		CardImage:   l.CardImage,
	}, nil
}

// listingForReserve es un anuncio activo desde el que se puede surtir una
// línea del carrito.
type listingForReserve struct {
	id       int64
	quantity int
	priceUSD float64
	priceCOP float64
	cardID   int64
	cardName string
	variant  string
	language string
	imageURL string
}

// Reserve agrega (o incrementa) una carta en el carrito persistente del
// usuario. El carrito no aparta stock: solo se comprueba que quepa en el
// inventario físico.
//
// Una misma carta, idioma y acabado puede estar repartida en varios listings de
// dueños distintos. La cantidad pedida se reparte entre todos los listings
// activos (del más barato al más caro) creando o incrementando una línea por
// listing, en vez de limitarse al stock de uno solo. Si entre todos no alcanza,
// devuelve reservation.ErrInsufficientStock y no deja cambios a medias.
//
// `durationMinutes` se conserva por compatibilidad de la interfaz, pero ya no
// se usa: el carrito no vence.
func (r *ReservationRepository) Reserve(ctx context.Context, input reservation.ReserveInput, durationMinutes int) (reservation.Reservation, error) {
	if input.Quantity <= 0 {
		return reservation.Reservation{}, reservation.ErrInsufficientStock
	}

	var result reservation.Reservation
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		listings, err := listingsForReserveTx(ctx, tx, input.CardID, input.Language, input.VariantName)
		if err != nil {
			return err
		}
		if len(listings) == 0 {
			return reservation.ErrInvalidListing
		}

		ids := make([]int64, len(listings))
		for i, l := range listings {
			ids[i] = l.id
		}
		// Lo que el usuario ya tiene en el carrito por listing descuenta de su
		// capacidad: una línea no puede superar el stock físico de su listing.
		current, err := cartQuantitiesTx(ctx, tx, input.UserID, ids)
		if err != nil {
			return err
		}

		// Del más barato al más caro (el catálogo anuncia el precio "desde").
		// Con precios iguales, el id menor mantiene el reparto determinista.
		ordered := append([]listingForReserve(nil), listings...)
		sort.SliceStable(ordered, func(i, j int) bool {
			if ordered[i].priceCOP != ordered[j].priceCOP {
				return ordered[i].priceCOP < ordered[j].priceCOP
			}
			return ordered[i].id < ordered[j].id
		})

		remaining := input.Quantity
		bestAdd := -1
		for _, l := range ordered {
			free := l.quantity - current[l.id]
			if free <= 0 {
				continue
			}
			add := min(free, remaining)
			if add <= 0 {
				break
			}

			var (
				lineID  int64
				lineQty int
			)
			// Upsert atómico: una línea por usuario+listing. El carrito no tiene
			// fecha de vencimiento ni estado de reserva.
			if err := tx.QueryRow(ctx, `
				INSERT INTO cart_items (user_id, listing_id, quantity)
				VALUES ($1, $2, $3)
				ON CONFLICT (user_id, listing_id)
				DO UPDATE SET quantity = cart_items.quantity + EXCLUDED.quantity,
				              updated_at = now()
				RETURNING id, quantity
			`, input.UserID, l.id, add).Scan(&lineID, &lineQty); err != nil {
				return fmt.Errorf("agregar al carrito: %w", err)
			}
			// Cambiar la cantidad invalida el pago abierto que incluía la línea.
			if err := closeCheckoutsHoldingTx(ctx, tx, lineID); err != nil {
				return err
			}

			// Se devuelve la línea que más unidades aportó al pedido: es la que
			// mejor representa lo que el cliente acaba de agregar.
			if add > bestAdd {
				bestAdd = add
				result.ID = lineID
				result.ListingID = l.id
				result.Quantity = lineQty
				result.MaxQuantity = l.quantity
				result.CardID = l.cardID
				result.CardName = l.cardName
				result.VariantName = l.variant
				result.Language = l.language
				result.PriceUSD = l.priceUSD
				result.PriceCOP = l.priceCOP
				result.CardImage = l.imageURL
			}

			remaining -= add
			if remaining == 0 {
				break
			}
		}
		if remaining > 0 {
			return reservation.ErrInsufficientStock
		}

		// La respuesta se agrupa igual que GET /cart: si la cantidad se surtió
		// de varios listings del mismo precio, se devuelve un solo ítem.
		grouped, err := groupedReservationTx(ctx, tx, input.UserID, cartGroupKey{
			cardID: result.CardID, variant: result.VariantName, language: result.Language,
			priceUSD: result.PriceUSD, priceCOP: result.PriceCOP,
		})
		if err != nil {
			return err
		}
		result = grouped
		return nil
	})
	if err != nil {
		return reservation.Reservation{}, err
	}
	result.UserID = input.UserID
	return result, nil
}

// listingsForReserveTx devuelve los listings activos con stock de una carta e
// idioma (y acabado, si se indica), bloqueados en orden de id para serializar
// reservas concurrentes sin interbloquearse.
func listingsForReserveTx(ctx context.Context, tx pgx.Tx, cardID int64, language, variantName string) ([]listingForReserve, error) {
	query := `
		SELECT il.id, il.quantity, il.price_usd, il.price_cop,
		       cv.card_id, c.name, cv.variant_name, il.language,
		       COALESCE(
		           (SELECT vi.small_url FROM card_images vi WHERE vi.variant_id = cv.id AND vi.small_url <> '' LIMIT 1),
		           (SELECT ci.small_url FROM card_images ci WHERE ci.card_id = c.id AND ci.small_url <> '' LIMIT 1),
		           ''
		       )
		  FROM inventory_listings il
		  JOIN card_variants cv ON cv.id = il.variant_id
		  JOIN cards c ON c.id = cv.card_id
		 WHERE cv.card_id = $1
		   AND il.language = $2
		   AND il.status = 'active'
		   AND il.quantity > 0`
	args := []any{cardID, language}
	if variantName != "" {
		query += ` AND LOWER(cv.variant_name) = LOWER($3)`
		args = append(args, variantName)
	}
	query += ` ORDER BY il.id FOR UPDATE OF il`

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("buscar listings para reserva: %w", err)
	}
	defer rows.Close()

	var out []listingForReserve
	for rows.Next() {
		var l listingForReserve
		if err := rows.Scan(&l.id, &l.quantity, &l.priceUSD, &l.priceCOP,
			&l.cardID, &l.cardName, &l.variant, &l.language, &l.imageURL); err != nil {
			return nil, fmt.Errorf("escanear listing para reserva: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// cartQuantitiesTx devuelve las cantidades que el usuario ya tiene en el
// carrito para esos listings, bloqueando las líneas para que dos "agregar"
// simultáneos no lean el mismo valor.
func cartQuantitiesTx(ctx context.Context, tx pgx.Tx, userID string, listingIDs []int64) (map[int64]int, error) {
	current := make(map[int64]int, len(listingIDs))
	if len(listingIDs) == 0 {
		return current, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT listing_id, quantity
		  FROM cart_items
		 WHERE user_id = $1 AND listing_id = ANY($2)
		 FOR UPDATE`, userID, listingIDs)
	if err != nil {
		return nil, fmt.Errorf("leer líneas del carrito: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			listingID int64
			quantity  int
		)
		if err := rows.Scan(&listingID, &quantity); err != nil {
			return nil, fmt.Errorf("escanear línea del carrito: %w", err)
		}
		current[listingID] = quantity
	}
	return current, rows.Err()
}

// maxQuantitySQL es el tope del selector: el stock físico del listing (0 si no
// está activo). No descuenta lo que haya en otros carritos porque esas líneas
// no apartan stock.
const maxQuantitySQL = `GREATEST(
		       CASE WHEN il.status = 'active' THEN il.quantity ELSE 0 END,
		       0)::int`

// ListActiveByUser devuelve el carrito agrupado por oferta: una fila por
// (carta, idioma, acabado y precio), aunque las unidades se surtan de varios
// listings/dueños. El id devuelto es el de la línea más antigua del grupo y
// sirve de ancla para editar o quitar todo el grupo.
func (r *ReservationRepository) ListActiveByUser(ctx context.Context, userID string) ([]reservation.Reservation, error) {
	rows, err := r.db.Query(ctx, `
		WITH grouped AS (
			SELECT MIN(cr.id) AS id,
			       MIN(cr.listing_id) AS listing_id,
			       SUM(cr.quantity)::int AS quantity,
			       MIN(cr.created_at) AS created_at,
			       c.id AS card_id, c.name AS card_name,
			       lcv.variant_name, lcv.id AS variant_id,
			       il.language,
			       il.price_usd::float8 AS price_usd,
			       il.price_cop::float8 AS price_cop
			  FROM cart_items cr
			  JOIN inventory_listings il ON il.id = cr.listing_id
			  JOIN card_variants lcv ON lcv.id = il.variant_id
			  JOIN cards c ON c.id = lcv.card_id
			 WHERE cr.user_id = $1
			 GROUP BY c.id, c.name, lcv.variant_name, lcv.id, il.language,
			          il.price_usd::float8, il.price_cop::float8
		)
		SELECT g.id, g.listing_id, g.quantity, to_timestamp(0),
		       g.card_id, g.card_name, g.variant_name, g.variant_id, g.language,
		       g.price_usd, g.price_cop,
		       (SELECT GREATEST(SUM(GREATEST(il2.quantity, 0)), 0)::int
		          FROM inventory_listings il2
		          JOIN card_variants cv2 ON cv2.id = il2.variant_id
		         WHERE cv2.card_id = g.card_id
		           AND cv2.variant_name = g.variant_name
		           AND il2.language = g.language
		           AND il2.price_usd::float8 = g.price_usd
		           AND il2.price_cop::float8 = g.price_cop
		           AND il2.status = 'active'),
		       COALESCE(
		           (SELECT vi.small_url FROM card_images vi WHERE vi.variant_id = g.variant_id AND vi.small_url <> '' LIMIT 1),
		           (SELECT ci.small_url FROM card_images ci WHERE ci.card_id = g.card_id AND ci.small_url <> '' LIMIT 1),
		           ''
		       )
		  FROM grouped g
		 ORDER BY g.created_at DESC, g.id
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("listar reservas: %w", err)
	}
	defer rows.Close()

	var out []reservation.Reservation
	for rows.Next() {
		var res reservation.Reservation
		// variantID solo fuerza el agrupado de Postgres; no se expone.
		var variantID int64
		if err := rows.Scan(
			&res.ID, &res.ListingID, &res.Quantity, &res.ExpiresAt,
			&res.CardID, &res.CardName, &res.VariantName, &variantID, &res.Language,
			&res.PriceUSD, &res.PriceCOP, &res.MaxQuantity, &res.CardImage,
		); err != nil {
			return nil, fmt.Errorf("escanear reserva: %w", err)
		}
		out = append(out, res)
	}
	return out, rows.Err()
}

func (r *ReservationRepository) ListActiveByUserAndIDs(ctx context.Context, userID string, ids []int64) ([]reservation.Reservation, error) {
	rows, err := r.db.Query(ctx, `
		SELECT cr.id, cr.listing_id, cr.quantity, to_timestamp(0),
		       c.id, c.name, lcv.variant_name, cr.listing_id,
		       il.language, il.price_usd, il.price_cop, `+maxQuantitySQL+`,
		       COALESCE(
		           (SELECT vi.small_url FROM card_images vi WHERE vi.variant_id = lcv.id AND vi.small_url <> '' LIMIT 1),
		           (SELECT ci.small_url FROM card_images ci WHERE ci.card_id = c.id AND ci.small_url <> '' LIMIT 1),
		           ''
		       )
		FROM cart_items cr
		JOIN inventory_listings il ON il.id = cr.listing_id
		JOIN card_variants lcv ON lcv.id = il.variant_id
		JOIN cards c ON c.id = lcv.card_id
		WHERE cr.user_id = $1 AND cr.id = ANY($2)
		ORDER BY cr.created_at DESC
	`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("listar reservas por ids: %w", err)
	}
	defer rows.Close()

	var out []reservation.Reservation
	for rows.Next() {
		var res reservation.Reservation
		if err := rows.Scan(
			&res.ID, &res.ListingID, &res.Quantity, &res.ExpiresAt,
			&res.CardID, &res.CardName, &res.VariantName, &res.ListingID,
			&res.Language, &res.PriceUSD, &res.PriceCOP, &res.MaxQuantity,
			&res.CardImage,
		); err != nil {
			return nil, fmt.Errorf("escanear reserva por ids: %w", err)
		}
		out = append(out, res)
	}
	return out, rows.Err()
}

// ExpandCartItemIDs convierte los ids ancla que devuelve GET /cart (el mínimo
// de cada grupo) en todas las líneas reales del grupo. El checkout sigue
// trabajando por línea para descontar cada listing, pero el carrito se muestra
// como un solo ítem. Devuelve reservation.ErrNotFound si algún ancla ya no
// pertenece al usuario.
func (r *ReservationRepository) ExpandCartItemIDs(ctx context.Context, userID string, ids []int64) ([]int64, error) {
	ids = uniqueIDs(ids)
	if len(ids) == 0 {
		return nil, nil
	}

	var found int
	if err := r.db.QueryRow(ctx, `
		SELECT count(*)::int FROM cart_items
		 WHERE user_id = $1 AND id = ANY($2)
	`, userID, ids).Scan(&found); err != nil {
		return nil, fmt.Errorf("verificar líneas del carrito: %w", err)
	}
	if found != len(ids) {
		return nil, reservation.ErrNotFound
	}

	rows, err := r.db.Query(ctx, `
		WITH anchors AS (
			SELECT DISTINCT cv.card_id, cv.variant_name, il.language,
			       il.price_usd::float8 AS price_usd, il.price_cop::float8 AS price_cop
			  FROM cart_items cr
			  JOIN inventory_listings il ON il.id = cr.listing_id
			  JOIN card_variants cv ON cv.id = il.variant_id
			 WHERE cr.user_id = $1 AND cr.id = ANY($2)
		)
		SELECT DISTINCT c.id
		  FROM cart_items c
		  JOIN inventory_listings il2 ON il2.id = c.listing_id
		  JOIN card_variants cv2 ON cv2.id = il2.variant_id
		  JOIN anchors a ON cv2.card_id = a.card_id
		                AND cv2.variant_name = a.variant_name
		                AND il2.language = a.language
		                AND il2.price_usd::float8 = a.price_usd
		                AND il2.price_cop::float8 = a.price_cop
		 WHERE c.user_id = $1
		 ORDER BY c.id
	`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("expandir líneas del carrito: %w", err)
	}
	defer rows.Close()

	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("escanear línea expandida: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// uniqueIDs quita duplicados conservando el orden.
func uniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func (r *ReservationRepository) Confirm(ctx context.Context, userID string, ids []int64) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := confirmReservationsStrictTx(ctx, tx, userID, ids, reservation.LogSold); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// confirmReservationsStrictTx consume las líneas del carrito que se están
// vendiendo. Si alguna ya no existe (el cliente la quitó o cambió el carrito)
// devuelve reservation.ErrNotFound y la transacción completa hace rollback.
func confirmReservationsStrictTx(ctx context.Context, tx pgx.Tx, userID string, ids []int64, logStatus string) error {
	if len(ids) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `
		DELETE FROM cart_items WHERE user_id = $1 AND id = ANY($2)
	`, userID, ids)
	if err != nil {
		return fmt.Errorf("consumir líneas del carrito: %w", err)
	}
	if int(tag.RowsAffected()) != len(ids) {
		return reservation.ErrNotFound
	}
	return nil
}

// ExtendExpiry ya no modifica el carrito: las líneas no vencen. Se conserva
// para la interfaz y solo verifica que sigan existiendo, devolviendo
// reservation.ErrNotFound si alguna se quitó entre la lectura y el pago.
func (r *ReservationRepository) ExtendExpiry(ctx context.Context, userID string, ids []int64, minutes int) error {
	if len(ids) == 0 {
		return nil
	}
	var active int
	if err := r.db.QueryRow(ctx, `
		SELECT count(*)::int FROM cart_items
		WHERE user_id = $1 AND id = ANY($2)
	`, userID, ids).Scan(&active); err != nil {
		return fmt.Errorf("verificar líneas del carrito: %w", err)
	}
	if active != len(ids) {
		return reservation.ErrNotFound
	}
	return nil
}

// cartGroupKey identifica una oferta del carrito: carta, acabado, idioma y
// precio. Las líneas con la misma clave se muestran como un solo ítem aunque
// vengan de listings/dueños distintos.
type cartGroupKey struct {
	cardID   int64
	variant  string
	language string
	priceUSD float64
	priceCOP float64
}

type cartGroupListing struct {
	id    int64
	stock int
}

type cartGroupRow struct {
	id        int64
	listingID int64
	quantity  int
}

// cartItemGroupKeyTx resuelve la clave de grupo de una línea concreta.
func cartItemGroupKeyTx(ctx context.Context, tx pgx.Tx, userID string, id int64) (cartGroupKey, error) {
	var key cartGroupKey
	err := tx.QueryRow(ctx, `
		SELECT cv.card_id, cv.variant_name, il.language,
		       il.price_usd::float8, il.price_cop::float8
		  FROM cart_items cr
		  JOIN inventory_listings il ON il.id = cr.listing_id
		  JOIN card_variants cv ON cv.id = il.variant_id
		 WHERE cr.id = $1 AND cr.user_id = $2
	`, id, userID).Scan(&key.cardID, &key.variant, &key.language, &key.priceUSD, &key.priceCOP)
	if errors.Is(err, pgx.ErrNoRows) {
		return cartGroupKey{}, reservation.ErrNotFound
	}
	if err != nil {
		return cartGroupKey{}, fmt.Errorf("buscar línea del carrito: %w", err)
	}
	return key, nil
}

// groupedReservationTx arma el ítem agregado (todas las líneas del grupo) tal
// como lo devuelve GET /cart. Se usa tras agregar o editar cantidades para que
// la respuesta coincida con lo que verá el cliente.
func groupedReservationTx(ctx context.Context, tx pgx.Tx, userID string, key cartGroupKey) (reservation.Reservation, error) {
	var (
		res       reservation.Reservation
		variantID int64
	)
	err := tx.QueryRow(ctx, `
		WITH grouped AS (
			SELECT MIN(cr.id) AS id,
			       MIN(cr.listing_id) AS listing_id,
			       SUM(cr.quantity)::int AS quantity,
			       c.id AS card_id, c.name AS card_name,
			       lcv.variant_name, lcv.id AS variant_id,
			       il.language,
			       il.price_usd::float8 AS price_usd,
			       il.price_cop::float8 AS price_cop
			  FROM cart_items cr
			  JOIN inventory_listings il ON il.id = cr.listing_id
			  JOIN card_variants lcv ON lcv.id = il.variant_id
			  JOIN cards c ON c.id = lcv.card_id
			 WHERE cr.user_id = $1
			   AND c.id = $2
			   AND lcv.variant_name = $3
			   AND il.language = $4
			   AND il.price_usd::float8 = $5
			   AND il.price_cop::float8 = $6
			 GROUP BY c.id, c.name, lcv.variant_name, lcv.id, il.language,
			          il.price_usd::float8, il.price_cop::float8
		)
		SELECT g.id, g.listing_id, g.quantity, to_timestamp(0),
		       g.card_id, g.card_name, g.variant_name, g.variant_id, g.language,
		       g.price_usd, g.price_cop,
		       (SELECT GREATEST(SUM(GREATEST(il2.quantity, 0)), 0)::int
		          FROM inventory_listings il2
		          JOIN card_variants cv2 ON cv2.id = il2.variant_id
		         WHERE cv2.card_id = g.card_id
		           AND cv2.variant_name = g.variant_name
		           AND il2.language = g.language
		           AND il2.price_usd::float8 = g.price_usd
		           AND il2.price_cop::float8 = g.price_cop
		           AND il2.status = 'active'),
		       COALESCE(
		           (SELECT vi.small_url FROM card_images vi WHERE vi.variant_id = g.variant_id AND vi.small_url <> '' LIMIT 1),
		           (SELECT ci.small_url FROM card_images ci WHERE ci.card_id = g.card_id AND ci.small_url <> '' LIMIT 1),
		           ''
		       )
		  FROM grouped g
	`, userID, key.cardID, key.variant, key.language, key.priceUSD, key.priceCOP).Scan(
		&res.ID, &res.ListingID, &res.Quantity, &res.ExpiresAt,
		&res.CardID, &res.CardName, &res.VariantName, &variantID, &res.Language,
		&res.PriceUSD, &res.PriceCOP, &res.MaxQuantity, &res.CardImage)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return reservation.Reservation{}, reservation.ErrNotFound
		}
		return reservation.Reservation{}, fmt.Errorf("leer grupo del carrito: %w", err)
	}
	res.UserID = userID
	return res, nil
}

// Remove quita del carrito todo el grupo del ítem mostrado: si sus unidades se
// surtían de varios listings/dueños, se eliminan todas las líneas del grupo.
func (r *ReservationRepository) Remove(ctx context.Context, userID string, id int64) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		key, err := cartItemGroupKeyTx(ctx, tx, userID, id)
		if err != nil {
			return err
		}

		rows, err := tx.Query(ctx, `
			DELETE FROM cart_items c
			 USING inventory_listings il, card_variants cv
			 WHERE c.user_id = $1
			   AND c.listing_id = il.id
			   AND il.variant_id = cv.id
			   AND cv.card_id = $2
			   AND cv.variant_name = $3
			   AND il.language = $4
			   AND il.price_usd::float8 = $5
			   AND il.price_cop::float8 = $6
			RETURNING c.id
		`, userID, key.cardID, key.variant, key.language, key.priceUSD, key.priceCOP)
		if err != nil {
			return fmt.Errorf("quitar cartas del carrito: %w", err)
		}
		var removed []int64
		for rows.Next() {
			var lineID int64
			if err := rows.Scan(&lineID); err != nil {
				rows.Close()
				return fmt.Errorf("escanear línea quitada: %w", err)
			}
			removed = append(removed, lineID)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(removed) == 0 {
			return reservation.ErrNotFound
		}
		// Quitar cambios en el carrito: el pago abierto que las incluía deja de
		// corresponder al monto que se le mostró al cliente.
		for _, lineID := range removed {
			if err := closeCheckoutsHoldingTx(ctx, tx, lineID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReleaseActiveByID quita una línea del carrito sin importar el usuario. Es la
// acción del panel admin para destrabar una línea atascada y cierra cualquier
// pago abierto que la retuviera.
func (r *ReservationRepository) ReleaseActiveByID(ctx context.Context, id int64) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM cart_items WHERE id = $1`, id)
		if err != nil {
			return fmt.Errorf("quitar línea del carrito: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return reservation.ErrNotFound
		}
		return closeCheckoutsHoldingTx(ctx, tx, id)
	})
}

// UpdateQuantity fija la cantidad del ítem del carrito. El id es el ancla del
// grupo que muestra GET /cart, así que la cantidad se reparte entre todos los
// listings de ese grupo. Bloquea los listings en orden de id y después las
// líneas, el mismo orden que Reserve, para no interbloquearse.
func (r *ReservationRepository) UpdateQuantity(ctx context.Context, userID string, id int64, quantity int) (reservation.Reservation, error) {
	if quantity < 1 {
		return reservation.Reservation{}, reservation.ErrInvalidQuantity
	}

	var res reservation.Reservation
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		key, err := cartItemGroupKeyTx(ctx, tx, userID, id)
		if err != nil {
			return err
		}

		// Listings del grupo, bloqueados en orden de id. Un listing pausado no
		// tiene stock comprable (0): se puede bajar, no subir.
		listings := []cartGroupListing{}
		rowsListings, err := tx.Query(ctx, `
			SELECT il.id, CASE WHEN il.status = 'active' THEN il.quantity ELSE 0 END
			  FROM inventory_listings il
			  JOIN card_variants cv ON cv.id = il.variant_id
			 WHERE cv.card_id = $1
			   AND cv.variant_name = $2
			   AND il.language = $3
			   AND il.price_usd::float8 = $4
			   AND il.price_cop::float8 = $5
			 ORDER BY il.id
			 FOR UPDATE OF il
		`, key.cardID, key.variant, key.language, key.priceUSD, key.priceCOP)
		if err != nil {
			return fmt.Errorf("bloquear listings del grupo: %w", err)
		}
		for rowsListings.Next() {
			var l cartGroupListing
			if err := rowsListings.Scan(&l.id, &l.stock); err != nil {
				rowsListings.Close()
				return fmt.Errorf("escanear listing del grupo: %w", err)
			}
			listings = append(listings, l)
		}
		rowsListings.Close()
		if err := rowsListings.Err(); err != nil {
			return err
		}

		// Líneas actuales del grupo.
		groupRows := []cartGroupRow{}
		existing := map[int64]int{}
		rowsCart, err := tx.Query(ctx, `
			SELECT cr.id, cr.listing_id, cr.quantity
			  FROM cart_items cr
			  JOIN inventory_listings il ON il.id = cr.listing_id
			  JOIN card_variants cv ON cv.id = il.variant_id
			 WHERE cr.user_id = $1
			   AND cv.card_id = $2
			   AND cv.variant_name = $3
			   AND il.language = $4
			   AND il.price_usd::float8 = $5
			   AND il.price_cop::float8 = $6
			 ORDER BY cr.id
			 FOR UPDATE OF cr
		`, userID, key.cardID, key.variant, key.language, key.priceUSD, key.priceCOP)
		if err != nil {
			return fmt.Errorf("bloquear líneas del grupo: %w", err)
		}
		for rowsCart.Next() {
			var row cartGroupRow
			if err := rowsCart.Scan(&row.id, &row.listingID, &row.quantity); err != nil {
				rowsCart.Close()
				return fmt.Errorf("escanear línea del grupo: %w", err)
			}
			groupRows = append(groupRows, row)
			existing[row.listingID] = row.quantity
		}
		rowsCart.Close()
		if err := rowsCart.Err(); err != nil {
			return err
		}
		if len(groupRows) == 0 {
			return reservation.ErrNotFound
		}

		// Con el pago en curso el monto ya se le mostró al cliente en Bold.
		rowIDs := make([]int64, len(groupRows))
		currentTotal := 0
		for i, row := range groupRows {
			rowIDs[i] = row.id
			currentTotal += row.quantity
		}
		var inCheckout bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM payment_checkouts
				 WHERE status = 'open' AND expires_at > now() AND reservation_ids && $1::bigint[]
			)
		`, rowIDs).Scan(&inCheckout); err != nil {
			return fmt.Errorf("buscar pago en curso del grupo: %w", err)
		}
		if inCheckout {
			return reservation.ErrCheckoutInProgress
		}

		switch {
		case quantity > currentTotal:
			// Subir: se reparte el aumento entre los listings con hueco.
			delta := quantity - currentTotal
			for _, l := range listings {
				free := l.stock - existing[l.id]
				if free <= 0 {
					continue
				}
				add := min(free, delta)
				if add <= 0 {
					break
				}
				var lineID int64
				if err := tx.QueryRow(ctx, `
					INSERT INTO cart_items (user_id, listing_id, quantity)
					VALUES ($1, $2, $3)
					ON CONFLICT (user_id, listing_id)
					DO UPDATE SET quantity = cart_items.quantity + EXCLUDED.quantity,
					              updated_at = now()
					RETURNING id
				`, userID, l.id, add).Scan(&lineID); err != nil {
					return fmt.Errorf("actualizar cantidad del carrito: %w", err)
				}
				// Un checkout abierto ya vencido sigue apuntando a la línea con
				// el monto viejo; se cierra igual que al agregar o quitar.
				if err := closeCheckoutsHoldingTx(ctx, tx, lineID); err != nil {
					return err
				}
				delta -= add
				if delta == 0 {
					break
				}
			}
			if delta > 0 {
				return reservation.ErrInsufficientStock
			}
		case quantity < currentTotal:
			// Bajar: se recortan primero las líneas de id mayor para conservar
			// el id ancla (el menor) mientras quede al menos una unidad.
			remove := currentTotal - quantity
			sort.Slice(groupRows, func(i, j int) bool { return groupRows[i].id > groupRows[j].id })
			for _, row := range groupRows {
				if remove == 0 {
					break
				}
				cut := min(row.quantity, remove)
				if cut <= 0 {
					continue
				}
				if cut == row.quantity {
					if _, err := tx.Exec(ctx, `DELETE FROM cart_items WHERE id = $1`, row.id); err != nil {
						return fmt.Errorf("quitar línea del carrito: %w", err)
					}
				} else if _, err := tx.Exec(ctx, `
					UPDATE cart_items SET quantity = quantity - $2, updated_at = now() WHERE id = $1
				`, row.id, cut); err != nil {
					return fmt.Errorf("actualizar cantidad del carrito: %w", err)
				}
				if err := closeCheckoutsHoldingTx(ctx, tx, row.id); err != nil {
					return err
				}
				remove -= cut
			}
		}

		res, err = groupedReservationTx(ctx, tx, userID, key)
		return err
	})
	if err != nil {
		return reservation.Reservation{}, err
	}
	return res, nil
}

// ReleaseExpired no hace nada: el carrito no vence (RN-CAR-05). Se mantiene
// para la interfaz y por compatibilidad con los jobs antiguos.
func (r *ReservationRepository) ReleaseExpired(ctx context.Context) (int64, error) {
	return 0, nil
}

// closeCheckoutsHoldingTx cierra los checkouts abiertos que incluyen la reserva
// indicada. Se llama cuando el cliente modifica esa línea del carrito (cambia su
// cantidad o la quita): el monto que Bold iba a cobrar quedó desactualizado.
// No libera reservas; el siguiente "Pagar" crea un checkout con el carrito nuevo.
func closeCheckoutsHoldingTx(ctx context.Context, tx pgx.Tx, reservationID int64) error {
	if _, err := tx.Exec(ctx, `
		UPDATE payment_checkouts SET status = 'expired'
		WHERE status = 'open' AND $1 = ANY(reservation_ids)
	`, reservationID); err != nil {
		return fmt.Errorf("cerrar checkouts de la reserva %d: %w", reservationID, err)
	}
	return nil
}

// logReservation registra un cambio de estado de una reserva en el historial.
// Resuelve el nombre y correo del cliente desde la tabla `users` en el momento
// del evento, para que queden guardados aunque la cuenta cambie después.
func logReservation(ctx context.Context, tx pgx.Tx, l reservation.ReservationLog) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO cart_reservation_logs
			(reservation_id, user_id, customer_name, customer_email,
			 card_id, card_name, variant_name, language, quantity,
			 price_usd, price_cop, status, return_reason)
		SELECT $1, $2,
		       TRIM(COALESCE(u.first_name,'') || ' ' || COALESCE(u.last_name,'')), COALESCE(u.email,''),
		       $3, $4, $5, $6, $7, $8, $9, $10, NULLIF($11, '')
		FROM users u
		WHERE u.id = $2
	`, l.ReservationID, l.UserID, l.CardID, l.CardName, l.VariantName, l.Language,
		l.Quantity, l.PriceUSD, l.PriceCOP, l.Status, l.ReturnReason); err != nil {
		return fmt.Errorf("registrar log de reserva: %w", err)
	}
	return nil
}

// reservationLogsSQL lee el historial de reservas de cartas y productos. Las
// tablas de estado del carrito ya no existen; el plazo de recogida se resuelve
// desde el snapshot de la venta.
const reservationLogsSQL = `
	SELECT 'card' AS kind, l.id, l.reservation_id, COALESCE(l.user_id::text, '') AS user_id,
	       l.customer_name, l.customer_email,
	       l.card_id, l.card_name, l.variant_name, l.language,
	       0::bigint AS product_id, ''::text AS title,
	       l.quantity, l.price_usd::float8 AS price_usd, l.price_cop::float8 AS price_cop,
	       l.status, COALESCE(l.return_reason, '') AS return_reason, l.created_at,
	       CASE
	           WHEN l.status = 'reservada' THEN (
	               SELECT s.pickup_deadline FROM sales s
	               WHERE s.status = 'pending_pickup' AND l.reservation_id = ANY(s.reservation_ids)
	               ORDER BY s.id DESC LIMIT 1
	           )
	       END AS expires_at,
	       false AS in_checkout
	FROM cart_reservation_logs l
	UNION ALL
	SELECT 'product', l.id, l.reservation_id, COALESCE(l.user_id::text, ''),
	       l.customer_name, l.customer_email,
	       0::bigint, ''::text, ''::text, ''::text,
	       COALESCE(l.product_id, 0), l.title,
	       l.quantity, 0::float8, l.price_cop::float8,
	       l.status, COALESCE(l.return_reason, ''), l.created_at,
	       CASE
	           WHEN l.status = 'reservada' THEN (
	               SELECT s.pickup_deadline FROM sales s
	               WHERE s.status = 'pending_pickup' AND l.reservation_id = ANY(s.product_reservation_ids)
	               ORDER BY s.id DESC LIMIT 1
	           )
	       END,
	       false
	FROM product_reservation_logs l
`

// ListReservationLogs devuelve el historial de reservas de cartas y productos,
// más recientes primero, con filtros y el total de resultados sin paginar.
func (r *ReservationRepository) ListReservationLogs(ctx context.Context, f reservation.LogFilter) ([]reservation.ReservationLog, int, error) {
	var (
		conds []string
		args  []any
	)
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if !f.From.IsZero() {
		conds = append(conds, "created_at >= "+arg(f.From))
	}
	if !f.To.IsZero() {
		conds = append(conds, "created_at < "+arg(f.To))
	}
	if f.Status != "" {
		conds = append(conds, "status = "+arg(f.Status))
	}
	if f.Kind != "" {
		conds = append(conds, "kind = "+arg(f.Kind))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := arg("%" + escapeLike(q) + "%")
		conds = append(conds, "(customer_name ILIKE "+like+" OR customer_email ILIKE "+like+
			" OR card_name ILIKE "+like+" OR title ILIKE "+like+")")
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := r.db.QueryRow(ctx, `SELECT count(*) FROM (`+reservationLogsSQL+`) logs`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("contar logs de reserva: %w", err)
	}

	n := len(args)
	rows, err := r.db.Query(ctx, `
		SELECT kind, id, reservation_id, user_id, customer_name, customer_email,
		       card_id, card_name, variant_name, language, product_id, title,
		       quantity, price_usd, price_cop, status, return_reason, created_at,
		       expires_at, in_checkout
		FROM (`+reservationLogsSQL+`) logs`+where+
		fmt.Sprintf(` ORDER BY created_at DESC, kind, id DESC LIMIT $%d OFFSET $%d`, n+1, n+2),
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("listar logs de reserva: %w", err)
	}
	defer rows.Close()

	out := []reservation.ReservationLog{}
	for rows.Next() {
		var (
			l         reservation.ReservationLog
			expiresAt *time.Time
		)
		if err := rows.Scan(
			&l.Kind, &l.ID, &l.ReservationID, &l.UserID, &l.CustomerName, &l.CustomerEmail,
			&l.CardID, &l.CardName, &l.VariantName, &l.Language, &l.ProductID, &l.Title,
			&l.Quantity, &l.PriceUSD, &l.PriceCOP, &l.Status, &l.ReturnReason, &l.CreatedAt,
			&expiresAt, &l.InCheckout,
		); err != nil {
			return nil, 0, fmt.Errorf("escanear log de reserva: %w", err)
		}
		if expiresAt != nil {
			l.ExpiresAt = *expiresAt
		}
		out = append(out, l)
	}
	return out, total, rows.Err()
}
