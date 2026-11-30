package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"trample-back/internal/domain/product"
)

// ProductReservationRepositoryPG es el stock temporal de los productos. Sigue
// las mismas reglas que ReservationRepository para las cartas (5 minutos, el
// stock solo se consume al vender, una línea por usuario y producto), pero sobre
// tablas propias.
type ProductReservationRepositoryPG struct {
	db *pgxpool.Pool
}

// NewProductReservationRepositoryPG construye el repositorio.
func NewProductReservationRepositoryPG(db *pgxpool.Pool) *ProductReservationRepositoryPG {
	return &ProductReservationRepositoryPG{db: db}
}

// Reserve aparta unidades del producto en una transacción.
//
// El producto se bloquea con FOR UPDATE para serializar reservas concurrentes:
// sin eso dos clientes podrían reservar la última unidad a la vez.
func (r *ProductReservationRepositoryPG) Reserve(ctx context.Context, in product.ReserveInput, holdMinutes int) (product.Reservation, error) {
	if in.Quantity <= 0 {
		return product.Reservation{}, product.ErrInsufficientStock
	}

	var res product.Reservation
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var (
			stock     int
			status    string
			title     string
			priceCOP  int64
			saleType  string
			userLimit *int
		)
		err := tx.QueryRow(ctx, `
			SELECT stock, status, title, price_cop, sale_type, user_limit, allows_partial_payment
			  FROM products WHERE id = $1
			   FOR UPDATE`, in.ProductID).Scan(&stock, &status, &title, &priceCOP, &saleType, &userLimit, &res.AllowsPartialPayment)
		if errors.Is(err, pgx.ErrNoRows) {
			return product.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("leer producto: %w", err)
		}
		// Un producto oculto no existe para el cliente.
		if status != product.StatusActive {
			return product.ErrNotFound
		}

		var current int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(quantity, 0)::int
			  FROM product_cart_items
			 WHERE user_id = $1 AND product_id = $2
			 FOR UPDATE`, in.UserID, in.ProductID).Scan(&current); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("leer línea del carrito: %w", err)
		}
		if current+in.Quantity > stock {
			return product.ErrInsufficientStock
		}
		purchased, err := purchasedQuantityTx(ctx, tx, in.UserID, in.ProductID)
		if err != nil {
			return err
		}
		if saleType == product.SaleTypePresale && userLimit != nil && purchased+current+in.Quantity > *userLimit {
			return product.ErrUserLimitExceeded
		}

		// Upsert por (usuario, producto): una sola línea por producto, sin
		// vencimiento ni estado de reserva.
		err = tx.QueryRow(ctx, `
			INSERT INTO product_cart_items (user_id, product_id, quantity)
			VALUES ($1, $2, $3)
			ON CONFLICT (user_id, product_id)
			DO UPDATE SET quantity   = product_cart_items.quantity + EXCLUDED.quantity,
			              updated_at = now()
			RETURNING id, quantity`,
			in.UserID, in.ProductID, in.Quantity).Scan(&res.ID, &res.Quantity)
		if err != nil {
			return fmt.Errorf("agregar producto al carrito: %w", err)
		}

		// Si cambió la cantidad, el pago abierto que incluía esta línea ya no
		// corresponde al carrito.
		if err := closeProductCheckoutsHoldingTx(ctx, tx, res.ID); err != nil {
			return err
		}

		res.UserID = in.UserID
		res.ProductID = in.ProductID
		res.SaleType = saleType
		res.UserLimit = userLimit
		res.Purchased = purchased
		res.MaxQuantity = stock
		if saleType == product.SaleTypePresale && userLimit != nil {
			res.MaxQuantity = max(0, min(stock, *userLimit-purchased))
		}
		res.Title = title
		res.PriceCOP = priceCOP
		return tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT url FROM product_images
			                  WHERE product_id = $1 AND url <> ''
			                  ORDER BY position LIMIT 1), '')`, in.ProductID).Scan(&res.ImageURL)
	})
	if err != nil {
		return product.Reservation{}, err
	}
	return res, nil
}

// ListActiveByUser devuelve las reservas vigentes del usuario, la más reciente primero.
func (r *ProductReservationRepositoryPG) ListActiveByUser(ctx context.Context, userID string) ([]product.Reservation, error) {
	return r.listActive(ctx, userID, nil)
}

// ListActiveByUserAndIDs devuelve las reservas vigentes del usuario con esos ids.
func (r *ProductReservationRepositoryPG) ListActiveByUserAndIDs(ctx context.Context, userID string, ids []int64) ([]product.Reservation, error) {
	if len(ids) == 0 {
		return []product.Reservation{}, nil
	}
	return r.listActive(ctx, userID, ids)
}

// listActive lista las reservas vigentes; ids nil significa todas las del usuario.
func (r *ProductReservationRepositoryPG) listActive(ctx context.Context, userID string, ids []int64) ([]product.Reservation, error) {
	rows, err := r.db.Query(ctx, `
		SELECT pr.id, pr.product_id, pr.quantity, to_timestamp(0), p.title, p.price_cop,
		       GREATEST(p.stock, 0)::int,
		       COALESCE((SELECT pi.url FROM product_images pi
		                  WHERE pi.product_id = p.id AND pi.url <> ''
		                  ORDER BY pi.position LIMIT 1), ''),
		       p.sale_type, p.user_limit, p.allows_partial_payment,
		       COALESCE((SELECT SUM(spi.quantity)::int
		                   FROM sale_product_items spi
		                   JOIN sales s ON s.id = spi.sale_id
		                  WHERE spi.product_id = p.id AND s.user_id = $1
		                    AND s.status <> 'cancelled'), 0)::int
		  FROM product_cart_items pr
		  JOIN products p ON p.id = pr.product_id
		 WHERE pr.user_id = $1
		   AND p.status = 'active'
		   AND ($2::bigint[] IS NULL OR pr.id = ANY($2))
		 ORDER BY pr.created_at DESC, pr.id DESC`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("listar reservas de productos: %w", err)
	}
	defer rows.Close()

	out := []product.Reservation{}
	for rows.Next() {
		res := product.Reservation{UserID: userID}
		var stock int
		if err := rows.Scan(&res.ID, &res.ProductID, &res.Quantity, &res.ExpiresAt,
			&res.Title, &res.PriceCOP, &stock, &res.ImageURL,
			&res.SaleType, &res.UserLimit, &res.AllowsPartialPayment, &res.Purchased); err != nil {
			return nil, fmt.Errorf("escanear reserva de producto: %w", err)
		}
		res.MaxQuantity = stock
		if res.SaleType == product.SaleTypePresale && res.UserLimit != nil {
			res.MaxQuantity = max(0, min(stock, *res.UserLimit-res.Purchased))
		}
		out = append(out, res)
	}
	return out, rows.Err()
}

// ExtendExpiry ya no modifica el carrito: las líneas no vencen. Solo verifica
// que sigan existiendo.
func (r *ProductReservationRepositoryPG) ExtendExpiry(ctx context.Context, userID string, ids []int64, minutes int) error {
	if len(ids) == 0 {
		return nil
	}
	var active int
	if err := r.db.QueryRow(ctx, `
		SELECT count(*)::int FROM product_cart_items
		 WHERE user_id = $1 AND id = ANY($2)`, userID, ids).Scan(&active); err != nil {
		return fmt.Errorf("verificar líneas del carrito de productos: %w", err)
	}
	if active != len(ids) {
		return product.ErrNotFound
	}
	return nil
}

// Remove libera la reserva del usuario.
func (r *ProductReservationRepositoryPG) Remove(ctx context.Context, userID string, id int64) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			DELETE FROM product_cart_items WHERE id = $1 AND user_id = $2`, id, userID)
		if err != nil {
			return fmt.Errorf("quitar producto del carrito: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return product.ErrNotFound
		}
		// Quitar la línea cambia el total: el pago abierto que la incluía ya no sirve.
		return closeProductCheckoutsHoldingTx(ctx, tx, id)
	})
}

// ReleaseActiveByID quita una línea del carrito de productos sin importar el
// usuario. Se usa desde el panel admin para destrabar una línea atascada y
// cierra los pagos que la estuvieran reteniendo.
func (r *ProductReservationRepositoryPG) ReleaseActiveByID(ctx context.Context, id int64) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM product_cart_items WHERE id = $1`, id)
		if err != nil {
			return fmt.Errorf("quitar producto del carrito: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return product.ErrNotFound
		}
		return closeProductCheckoutsHoldingTx(ctx, tx, id)
	})
}

// UpdateQuantity fija la cantidad de una reserva activa del usuario. Bloquea
// primero el producto y después la reserva, el mismo orden que Reserve, para
// serializar contra otras reservas del producto. expires_at no se toca.
func (r *ProductReservationRepositoryPG) UpdateQuantity(ctx context.Context, userID string, id int64, quantity int) (product.Reservation, error) {
	if quantity < 1 {
		return product.Reservation{}, product.ErrInvalidQuantity
	}

	var res product.Reservation
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var productID int64
		err := tx.QueryRow(ctx, `
			SELECT product_id FROM product_cart_items
			 WHERE id = $1 AND user_id = $2`,
			id, userID).Scan(&productID)
		if errors.Is(err, pgx.ErrNoRows) {
			return product.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("buscar reserva de producto a editar: %w", err)
		}

		var (
			stock     int
			status    string
			saleType  string
			userLimit *int
		)
		if err := tx.QueryRow(ctx, `
			SELECT stock, status, title, price_cop, sale_type, user_limit, allows_partial_payment
			  FROM products WHERE id = $1
			   FOR UPDATE`, productID).Scan(&stock, &status, &res.Title, &res.PriceCOP, &saleType, &userLimit, &res.AllowsPartialPayment); err != nil {
			return fmt.Errorf("bloquear producto de la reserva: %w", err)
		}
		// Un producto oculto no aparece en el carrito: para el cliente no existe.
		if status != product.StatusActive {
			return product.ErrNotFound
		}

		// Se relee con la reserva bloqueada: entre la primera lectura y el
		// bloqueo del producto pudo venderse, quitarse o vencer.
		err = tx.QueryRow(ctx, `
			SELECT quantity, to_timestamp(0) FROM product_cart_items
			 WHERE id = $1 AND user_id = $2
			   FOR UPDATE`, id, userID).Scan(&res.Quantity, &res.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return product.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("bloquear reserva de producto a editar: %w", err)
		}

		// Con el pago en curso el monto ya se le mostró al cliente en Bold.
		var inCheckout bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM payment_checkouts
				 WHERE status = 'open' AND expires_at > now() AND $1 = ANY(product_reservation_ids))`,
			id).Scan(&inCheckout); err != nil {
			return fmt.Errorf("buscar pago en curso de la reserva de producto: %w", err)
		}
		if inCheckout {
			return product.ErrCheckoutInProgress
		}

		purchased, err := purchasedQuantityTx(ctx, tx, userID, productID)
		if err != nil {
			return err
		}
		res.MaxQuantity = stock
		if saleType == product.SaleTypePresale && userLimit != nil {
			res.MaxQuantity = max(0, min(stock, *userLimit-purchased))
			if purchased+quantity > *userLimit {
				return product.ErrUserLimitExceeded
			}
		}
		// Bajar siempre se permite, aunque el stock haya quedado por debajo.
		if quantity > res.Quantity && quantity > stock {
			return product.ErrInsufficientStock
		}
		res.SaleType = saleType
		res.UserLimit = userLimit
		res.Purchased = purchased

		res.ID = id
		res.UserID = userID
		res.ProductID = productID
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT url FROM product_images
			                  WHERE product_id = $1 AND url <> ''
			                  ORDER BY position LIMIT 1), '')`, productID).Scan(&res.ImageURL); err != nil {
			return fmt.Errorf("leer imagen del producto: %w", err)
		}
		if quantity == res.Quantity {
			return nil
		}

		if _, err := tx.Exec(ctx, `
			UPDATE product_cart_items SET quantity = $2, updated_at = now() WHERE id = $1`, id, quantity); err != nil {
			return fmt.Errorf("actualizar cantidad del carrito de productos: %w", err)
		}
		res.Quantity = quantity
		// Un checkout abierto ya vencido sigue apuntando a la línea con el monto
		// viejo; se cierra igual que al agregar o quitar.
		return closeProductCheckoutsHoldingTx(ctx, tx, id)
	})
	if err != nil {
		return product.Reservation{}, err
	}
	return res, nil
}

// ReleaseExpired no hace nada: el carrito de productos no vence. Se mantiene
// para la interfaz y por compatibilidad con los jobs antiguos.
func (r *ProductReservationRepositoryPG) ReleaseExpired(ctx context.Context) (int64, error) {
	return 0, nil
}

// closeProductCheckoutsHoldingTx cierra los checkouts abiertos que incluyen la
// reserva de producto indicada. No libera reservas: el siguiente "Pagar" crea un
// checkout con el carrito nuevo.
func closeProductCheckoutsHoldingTx(ctx context.Context, tx pgx.Tx, reservationID int64) error {
	if _, err := tx.Exec(ctx, `
		UPDATE payment_checkouts SET status = 'expired'
		 WHERE status = 'open' AND $1 = ANY(product_reservation_ids)`, reservationID); err != nil {
		return fmt.Errorf("cerrar checkouts de la reserva de producto %d: %w", reservationID, err)
	}
	return nil
}

// purchasedQuantityTx cuenta las unidades que el usuario ya compró de un
// producto en ventas no canceladas. Se usa para el límite por usuario de las
// preventas.
func purchasedQuantityTx(ctx context.Context, tx pgx.Tx, userID string, productID int64) (int, error) {
	var purchased int
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(spi.quantity), 0)::int
		  FROM sale_product_items spi
		  JOIN sales s ON s.id = spi.sale_id
		 WHERE spi.product_id = $1 AND s.user_id = $2 AND s.status <> 'cancelled'
	`, productID, userID).Scan(&purchased); err != nil {
		return 0, fmt.Errorf("calcular unidades compradas: %w", err)
	}
	return purchased, nil
}
