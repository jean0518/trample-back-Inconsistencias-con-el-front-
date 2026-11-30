package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"trample-back/internal/domain/sale"
)

func (r *SaleRepository) approvePresaleDepositTx(
	ctx context.Context,
	tx pgx.Tx,
	c sale.CheckoutIntent,
	paymentID string,
	review bool,
) (sale.PaymentApproval, error) {
	generalTotal := c.TotalCOP - c.PresalePaidCOP
	hasGeneral := len(c.Items) > 0 || len(c.ProductItems) > 0

	var createdSale *sale.Sale
	reservationShipping := c.ShippingCOP
	if hasGeneral {
		created, err := insertSale(ctx, tx, sale.Sale{
			UserID:           c.UserID,
			TotalCOP:         generalTotal,
			TotalUSD:         c.TotalUSD,
			ShippingCOP:      c.ShippingCOP,
			ShippingUSD:      c.ShippingUSD,
			Fulfillment:      c.Fulfillment,
			Address:          c.Address,
			City:             c.City,
			Phone:            c.Phone,
			PaymentMethod:    sale.PaymentBold,
			Status:           sale.StatusPaid,
			PaymentReference: c.Reference,
			BoldPaymentID:    paymentID,
			PaidAt:           time.Now(),
			RequiresReview:   review,
			ReservationIDs:   c.ReservationIDs,
			Items:            c.Items,
			ProductItems:     c.ProductItems,
		}, true, false)
		if err != nil {
			return sale.PaymentApproval{}, err
		}
		createdSale = &created
		reservationShipping = 0
	}

	res, err := createPresaleReservationTx(ctx, tx, c, reservationShipping, review)
	if err != nil {
		return sale.PaymentApproval{}, err
	}

	saleID := int64(0)
	if createdSale != nil {
		saleID = createdSale.ID
	}
	if _, err := tx.Exec(ctx, `
		UPDATE payment_checkouts
		SET status = $2, sale_id = NULLIF($3, 0), bold_payment_id = $4, paid_at = now(),
		    presale_reservation_id = $5
		WHERE reference = $1
	`, c.Reference, sale.CheckoutPaid, saleID, nullableStr(paymentID), res.ID); err != nil {
		return sale.PaymentApproval{}, fmt.Errorf("marcar checkout parcial como pagado: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return sale.PaymentApproval{}, err
	}
	if createdSale != nil {
		createdSale.JustCreated = true
	}
	return sale.PaymentApproval{Sale: createdSale, PresaleReservation: &res}, nil
}

func createPresaleReservationTx(
	ctx context.Context,
	tx pgx.Tx,
	c sale.CheckoutIntent,
	shippingCOP int64,
	review bool,
) (sale.PresaleReservation, error) {
	var res sale.PresaleReservation
	var resCreated time.Time
	err := tx.QueryRow(ctx, `
		INSERT INTO presale_reservations
			(user_id, status, total_cop, paid_cop, balance_cop,
			 fulfillment, address, city, phone, shipping_cop)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, created_at`,
		c.UserID, sale.PresaleReservationOpen, c.PresaleTotalCOP, c.PresalePaidCOP,
		c.PresaleTotalCOP-c.PresalePaidCOP, c.Fulfillment, c.Address, c.City, c.Phone, shippingCOP,
	).Scan(&res.ID, &resCreated)
	if err != nil {
		return sale.PresaleReservation{}, fmt.Errorf("crear reserva de preventa: %w", err)
	}
	res.CreatedAt = resCreated.Format(time.RFC3339)

	res.UserID = c.UserID
	res.Status = sale.PresaleReservationOpen
	res.TotalCOP = c.PresaleTotalCOP
	res.PaidCOP = c.PresalePaidCOP
	res.BalanceCOP = c.PresaleTotalCOP - c.PresalePaidCOP
	res.Fulfillment = c.Fulfillment
	res.Address = c.Address
	res.City = c.City
	res.Phone = c.Phone
	res.ShippingCOP = shippingCOP

	for _, it := range c.PresaleItems {
		var item sale.PresaleItem
		err := tx.QueryRow(ctx, `
			INSERT INTO presale_reservation_items
				(reservation_id, product_id, title, quantity, price_cop, line_total_cop)
			VALUES ($1, $2, $3, $4, $5, $6)
			RETURNING id`,
			res.ID, it.ProductID, it.Title, it.Quantity, it.PriceCOP, it.PriceCOP*int64(it.Quantity),
		).Scan(&item.ID)
		if err != nil {
			return sale.PresaleReservation{}, fmt.Errorf("crear línea de reserva: %w", err)
		}
		item.ReservationID = res.ID
		if it.ProductID != nil {
			item.ProductID = *it.ProductID
		}
		item.Title = it.Title
		item.Quantity = it.Quantity
		item.PriceCOP = it.PriceCOP
		item.LineTotalCOP = it.PriceCOP * int64(it.Quantity)
		res.Items = append(res.Items, item)
	}

	if c.PresalePaidCOP > 0 {
		var pay sale.PresalePayment
		var payCreated time.Time
		err := tx.QueryRow(ctx, `
			INSERT INTO presale_payments (reservation_id, amount_cop, method, reference)
			VALUES ($1, $2, 'bold', $3)
			RETURNING id, created_at`,
			res.ID, c.PresalePaidCOP, c.Reference,
		).Scan(&pay.ID, &payCreated)
		pay.CreatedAt = payCreated.Format(time.RFC3339)
		if err != nil {
			return sale.PresaleReservation{}, fmt.Errorf("registrar abono inicial: %w", err)
		}
		pay.ReservationID = res.ID
		pay.AmountCOP = c.PresalePaidCOP
		pay.Method = "bold"
		pay.Reference = c.Reference
		res.Payments = append(res.Payments, pay)
	}

	// El stock de la preventa queda retenido desde la reserva.
	if err := decrementProductStockTx(ctx, tx, c.PresaleItems); err != nil {
		return sale.PresaleReservation{}, err
	}
	return res, nil
}

func scanPresaleReservation(row pgx.Row) (sale.PresaleReservation, error) {
	var r sale.PresaleReservation
	var createdAt time.Time
	err := row.Scan(
		&r.ID, &r.UserID, &r.CustomerName, &r.CustomerEmail, &r.Status, &r.TotalCOP, &r.PaidCOP, &r.BalanceCOP,
		&r.Fulfillment, &r.Address, &r.City, &r.Phone, &r.ShippingCOP,
		&r.ConvertedSaleID, &createdAt,
	)
	if err == nil {
		r.CreatedAt = createdAt.Format(time.RFC3339)
	}
	return r, err
}

const presaleReservationSelect = `
	SELECT id, user_id::text,
	       (SELECT COALESCE(trim(concat_ws(' ', first_name, last_name)), '') FROM users WHERE id = user_id),
	       (SELECT COALESCE(email, '') FROM users WHERE id = user_id),
	       status, total_cop, paid_cop, balance_cop,
	       fulfillment, address, city, phone, shipping_cop,
	       COALESCE(converted_sale_id, 0), created_at
	  FROM presale_reservations`

func (r *SaleRepository) FindPresaleReservationByID(ctx context.Context, id int64) (sale.PresaleReservation, error) {
	res, err := scanPresaleReservation(r.db.QueryRow(ctx, presaleReservationSelect+` WHERE id = $1`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sale.PresaleReservation{}, sale.ErrPaymentNotFound
		}
		return sale.PresaleReservation{}, fmt.Errorf("buscar reserva de preventa: %w", err)
	}
	return r.loadPresaleReservation(ctx, res)
}

func (r *SaleRepository) loadPresaleReservation(ctx context.Context, res sale.PresaleReservation) (sale.PresaleReservation, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, reservation_id, product_id, title, quantity, price_cop, line_total_cop
		FROM presale_reservation_items WHERE reservation_id = $1 ORDER BY id`, res.ID)
	if err != nil {
		return sale.PresaleReservation{}, err
	}
	for rows.Next() {
		var it sale.PresaleItem
		if err := rows.Scan(&it.ID, &it.ReservationID, &it.ProductID, &it.Title, &it.Quantity, &it.PriceCOP, &it.LineTotalCOP); err != nil {
			rows.Close()
			return sale.PresaleReservation{}, err
		}
		res.Items = append(res.Items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sale.PresaleReservation{}, err
	}

	rows, err = r.db.Query(ctx, `
		SELECT id, reservation_id, amount_cop, method, COALESCE(reference, ''),
		       COALESCE(created_by::text, ''), created_at
		FROM presale_payments WHERE reservation_id = $1 ORDER BY created_at, id`, res.ID)
	if err != nil {
		return sale.PresaleReservation{}, err
	}
	for rows.Next() {
		var p sale.PresalePayment
		var createdAt time.Time
		if err := rows.Scan(&p.ID, &p.ReservationID, &p.AmountCOP, &p.Method, &p.Reference, &p.CreatedBy, &createdAt); err != nil {
			rows.Close()
			return sale.PresaleReservation{}, err
		}
		p.CreatedAt = createdAt.Format(time.RFC3339)
		res.Payments = append(res.Payments, p)
	}
	rows.Close()
	return res, rows.Err()
}

func (r *SaleRepository) ListPresaleReservationsByUser(ctx context.Context, userID string) ([]sale.PresaleReservation, error) {
	return r.listPresaleReservations(ctx, `WHERE user_id = $1`, []any{userID}, 100, 0)
}

func (r *SaleRepository) ListPresaleReservations(ctx context.Context, limit, offset int) ([]sale.PresaleReservation, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	return r.listPresaleReservations(ctx, ``, nil, limit, offset)
}

func (r *SaleRepository) listPresaleReservations(ctx context.Context, where string, args []any, limit, offset int) ([]sale.PresaleReservation, error) {
	query := presaleReservationSelect + ` ` + where + ` ORDER BY created_at DESC LIMIT $` + fmt.Sprint(len(args)+1) + ` OFFSET $` + fmt.Sprint(len(args)+2)
	rows, err := r.db.Query(ctx, query, append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("listar reservas de preventa: %w", err)
	}
	defer rows.Close()
	out := []sale.PresaleReservation{}
	for rows.Next() {
		res, err := scanPresaleReservation(rows)
		if err != nil {
			return nil, fmt.Errorf("escanear reserva de preventa: %w", err)
		}
		out = append(out, res)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i], err = r.loadPresaleReservation(ctx, out[i])
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// RegisterPresalePayment registra un abono en tienda. Si con este abono se
// completa el total, la reserva se convierte en venta sin volver a descontar
// stock (ya se retuvo al crearla).
func (r *SaleRepository) RegisterPresalePayment(ctx context.Context, id, amountCOP int64, method, createdBy string) (sale.PresaleReservation, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return sale.PresaleReservation{}, err
	}
	defer tx.Rollback(ctx)

	var balance int64
	var status string
	if err := tx.QueryRow(ctx, `
		SELECT balance_cop, status FROM presale_reservations WHERE id = $1 FOR UPDATE
	`, id).Scan(&balance, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sale.PresaleReservation{}, sale.ErrPaymentNotFound
		}
		return sale.PresaleReservation{}, err
	}
	if status != sale.PresaleReservationOpen {
		return sale.PresaleReservation{}, sale.ErrPaymentNotFound
	}
	if amountCOP <= 0 || amountCOP > balance {
		return sale.PresaleReservation{}, sale.ErrInvalidInput
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO presale_payments (reservation_id, amount_cop, method, created_by)
		VALUES ($1, $2, $3, NULLIF($4, '')::uuid)
	`, id, amountCOP, method, createdBy); err != nil {
		return sale.PresaleReservation{}, fmt.Errorf("registrar abono: %w", err)
	}

	newBalance := balance - amountCOP
	if newBalance > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE presale_reservations
			   SET paid_cop = paid_cop + $2, balance_cop = $3, updated_at = now()
			 WHERE id = $1`, id, amountCOP, newBalance); err != nil {
			return sale.PresaleReservation{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return sale.PresaleReservation{}, err
		}
		return r.FindPresaleReservationByID(ctx, id)
	}

	// Saldo completo: convertir a venta sin descontar stock de nuevo.
	res, err := scanPresaleReservation(tx.QueryRow(ctx, presaleReservationSelect+` WHERE id = $1`, id))
	if err != nil {
		return sale.PresaleReservation{}, err
	}
	items, err := loadPresaleItemsTx(ctx, tx, id)
	if err != nil {
		return sale.PresaleReservation{}, err
	}
	productItems := make([]sale.ProductItem, 0, len(items))
	for _, it := range items {
		pid := it.ProductID
		productItems = append(productItems, sale.ProductItem{
			ProductID: &pid, Title: it.Title, Quantity: it.Quantity, PriceCOP: it.PriceCOP,
		})
	}
	created, err := insertSale(ctx, tx, sale.Sale{
		UserID:        res.UserID,
		TotalCOP:      res.TotalCOP + res.ShippingCOP,
		ShippingCOP:   res.ShippingCOP,
		Fulfillment:   res.Fulfillment,
		Address:       res.Address,
		City:          res.City,
		Phone:         res.Phone,
		PaymentMethod: sale.PaymentMixed,
		Status:        sale.StatusPaid,
		PaidAt:        time.Now(),
		ProductItems:  productItems,
	}, true, true)
	if err != nil {
		return sale.PresaleReservation{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE presale_reservations
		   SET status = 'converted', paid_cop = total_cop, balance_cop = 0,
		       converted_sale_id = $2, updated_at = now()
		 WHERE id = $1`, id, created.ID); err != nil {
		return sale.PresaleReservation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return sale.PresaleReservation{}, err
	}
	return r.FindPresaleReservationByID(ctx, id)
}

func loadPresaleItemsTx(ctx context.Context, tx pgx.Tx, reservationID int64) ([]sale.PresaleItem, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, reservation_id, product_id, title, quantity, price_cop, line_total_cop
		FROM presale_reservation_items WHERE reservation_id = $1 ORDER BY id`, reservationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []sale.PresaleItem
	for rows.Next() {
		var it sale.PresaleItem
		if err := rows.Scan(&it.ID, &it.ReservationID, &it.ProductID, &it.Title, &it.Quantity, &it.PriceCOP, &it.LineTotalCOP); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}
