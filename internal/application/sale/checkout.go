package sale

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"trample-back/internal/domain/payment"
	"trample-back/internal/domain/reservation"
	"trample-back/internal/domain/sale"
	"trample-back/internal/ports/out"
)

// CreateCheckoutUseCase prepara el pago en línea con la pasarela.
//
// Es el equivalente de "el cliente pulsó Pagar": valida el pedido, comprueba
// que el stock siga disponible y devuelve los datos que el frontend necesita
// para abrir el modal de Bold.
//
// Lo importante es lo que NO hace: no registra ningún pedido. Lo que guarda es
// una intención de pago (sale.CheckoutIntent) identificada por la misma
// referencia que Bold usa como order-id. El pedido se crea únicamente cuando la
// pasarela confirma que el pago entró (SaleRepository.ApprovePayment).
type CreateCheckoutUseCase struct {
	reservations out.ReservationRepository
	products     out.ProductReservationRepository
	sales        out.SaleRepository
	gateway      out.PaymentGateway
	holdMinutes  int
	frontendURL  string
	users        userFinder
}

func NewCreateCheckoutUseCase(
	reservations out.ReservationRepository,
	sales out.SaleRepository,
	gateway out.PaymentGateway,
	holdMinutes int,
	frontendURL string,
) *CreateCheckoutUseCase {
	if holdMinutes <= 0 {
		holdMinutes = defaultHoldMinutes
	}
	return &CreateCheckoutUseCase{
		reservations: reservations,
		sales:        sales,
		gateway:      gateway,
		holdMinutes:  holdMinutes,
		frontendURL:  frontendURL,
	}
}

// WithProducts activa el cobro de productos propios junto con las cartas. Sin
// esto, un carrito con reservas de productos se rechaza.
func (uc *CreateCheckoutUseCase) WithProducts(p out.ProductReservationRepository) *CreateCheckoutUseCase {
	uc.products = p
	return uc
}

// WithEmailVerification exige que el cliente haya verificado su correo antes de
// pagar (el staff queda exento).
func (uc *CreateCheckoutUseCase) WithEmailVerification(users userFinder) *CreateCheckoutUseCase {
	uc.users = users
	return uc
}

// CreateCheckoutResult son los datos que el frontend necesita para abrir la
// pasarela: la referencia del checkout (para poder consultarlo después) y los
// parámetros del botón de pagos.
type CreateCheckoutResult struct {
	Checkout sale.CheckoutIntent
	Bold     payment.Checkout
}

// Execute deja listo el pago de las reservas `ids` del carrito de `input`.
//
// Si el cliente ya tenía un checkout abierto para ese mismo carrito (abrió el
// modal, lo cerró y volvió a pulsar Pagar), se devuelve ese mismo con la misma
// referencia: así Bold no ve dos pedidos para la misma compra. Los checkouts
// abiertos que no correspondan al carrito actual se cierran, conservando las
// reservas del carrito.
func (uc *CreateCheckoutUseCase) Execute(ctx context.Context, input sale.ConfirmInput, ids []int64) (CreateCheckoutResult, error) {
	productIDs := input.ProductReservationIDs
	if len(ids) == 0 && len(productIDs) == 0 {
		return CreateCheckoutResult{}, sale.ErrEmptyCart
	}
	// GET /cart devuelve un ítem agrupado por oferta; el checkout necesita las
	// líneas reales para descontar cada listing.
	if len(ids) > 0 {
		expanded, err := uc.reservations.ExpandCartItemIDs(ctx, input.UserID, ids)
		if err != nil {
			if errors.Is(err, reservation.ErrNotFound) {
				return CreateCheckoutResult{}, sale.ErrReservationExpired
			}
			return CreateCheckoutResult{}, err
		}
		ids = expanded
	}
	if !uc.gateway.Configured() {
		return CreateCheckoutResult{}, payment.ErrNotConfigured
	}
	input = normalizeFulfillment(input)
	if err := validateFulfillment(input); err != nil {
		return CreateCheckoutResult{}, err
	}
	if err := requireVerifiedEmail(ctx, uc.users, input); err != nil {
		return CreateCheckoutResult{}, err
	}
	phone, err := requirePhone(ctx, uc.users, input)
	if err != nil {
		return CreateCheckoutResult{}, err
	}
	if strings.TrimSpace(input.Phone) == "" {
		input.Phone = phone
	}

	cart, err := priceCart(ctx, uc.reservations, uc.products, input.UserID, ids, productIDs, input.Fulfillment)
	if err != nil {
		return CreateCheckoutResult{}, err
	}
	kind := sale.CheckoutKindSale
	chargeTotal := cart.totalCOP
	presaleItems := []sale.ProductItem{}
	presaleTotal := int64(0)
	presalePaid := int64(0)
	checkoutProductItems := cart.productItems

	if input.PresaleDepositCOP != nil {
		deposit := *input.PresaleDepositCOP
		if len(cart.presaleItems) == 0 || deposit <= 0 || deposit > cart.presaleTotalCOP {
			return CreateCheckoutResult{}, sale.ErrPartialPaymentInvalid
		}
		minimum := (cart.presaleTotalCOP + 1) / 2
		if deposit < minimum {
			return CreateCheckoutResult{}, sale.ErrPartialPaymentTooLow
		}
		// 100 % del valor de preventa es una compra completa, no una reserva.
		if deposit < cart.presaleTotalCOP {
			kind = sale.CheckoutKindPresaleDeposit
			chargeTotal = cart.totalCOP - cart.presaleTotalCOP + deposit
			presaleItems = cart.presaleItems
			presaleTotal = cart.presaleTotalCOP
			presalePaid = deposit
			checkoutProductItems = cart.generalProductItems
		}
	}

	if chargeTotal < minOnlinePaymentCOP {
		return CreateCheckoutResult{}, payment.ErrAmountTooLow
	}

	now := time.Now()
	checkout, err := uc.sales.FindOpenCheckoutByUser(ctx, input.UserID)
	if err != nil && !errors.Is(err, sale.ErrPaymentNotFound) {
		return CreateCheckoutResult{}, err
	}

	// matches indica si un checkout abierto corresponde a este mismo carrito.
	matches := func(c sale.CheckoutIntent) bool {
		return c.ExpiresAt.After(now) &&
			(c.Kind == kind || c.Kind == "") &&
			c.Fulfillment == input.Fulfillment &&
			c.TotalCOP == chargeTotal &&
			c.PresalePaidCOP == presalePaid &&
			sameReservations(c.ReservationIDs, ids) &&
			sameReservations(c.ProductReservationIDs, productIDs)
	}
	reuse := err == nil && matches(checkout)

	if reuse {
		// El carrito no aparta stock: solo se renueva la ventana del checkout. La
		// disponibilidad se volvió a comprobar en priceCart al empezar.
		expiresAt := now.Add(time.Duration(uc.holdMinutes) * time.Minute)
		checkout, err = uc.sales.ExtendCheckout(ctx, checkout.Reference, expiresAt)
		if err != nil {
			// El checkout se cerró entre la lectura y ahora; se vuelve a crear.
			checkout, err = uc.createOrJoin(ctx, input, cart, ids, now, matches, kind, chargeTotal, presaleItems, presaleTotal, presalePaid, checkoutProductItems)
			if err != nil {
				return CreateCheckoutResult{}, err
			}
		}
	} else {
		// El carrito cambió (o el checkout anterior venció): los checkouts
		// abiertos se cierran antes de crear el nuevo. Sus reservas no se
		// liberan, porque son las mismas que sostienen el carrito actual.
		if _, err := uc.sales.CloseOpenCheckouts(ctx, input.UserID); err != nil {
			return CreateCheckoutResult{}, err
		}
		checkout, err = uc.createOrJoin(ctx, input, cart, ids, now, matches, kind, chargeTotal, presaleItems, presaleTotal, presalePaid, checkoutProductItems)
		if err != nil {
			return CreateCheckoutResult{}, err
		}
	}

	return CreateCheckoutResult{
		Checkout: checkout,
		Bold:     uc.gateway.BuildCheckout(uc.checkoutRequest(checkout, input)),
	}, nil
}

// createOrJoin crea el checkout nuevo. Si otro "Pagar" simultáneo del mismo
// usuario ganó la carrera (el índice único permite un solo checkout abierto por
// usuario), se une a ese en vez de fallar, siempre que corresponda al mismo
// carrito; si no, devuelve sale.ErrCheckoutConflict para que el cliente reintente.
func (uc *CreateCheckoutUseCase) createOrJoin(
	ctx context.Context,
	input sale.ConfirmInput,
	cart pricedCart,
	ids []int64,
	now time.Time,
	matches func(sale.CheckoutIntent) bool,
	kind string,
	chargeTotal int64,
	presaleItems []sale.ProductItem,
	presaleTotal, presalePaid int64,
	checkoutProductItems []sale.ProductItem,
) (sale.CheckoutIntent, error) {
	checkout, err := uc.newCheckout(ctx, input, cart, ids, now, kind, chargeTotal, presaleItems, presaleTotal, presalePaid, checkoutProductItems)
	if !errors.Is(err, sale.ErrCheckoutConflict) {
		return checkout, err
	}
	existing, findErr := uc.sales.FindOpenCheckoutByUser(ctx, input.UserID)
	if findErr == nil && matches(existing) {
		return existing, nil
	}
	return sale.CheckoutIntent{}, sale.ErrCheckoutConflict
}

// newCheckout guarda una intención de pago nueva. El carrito ya no retiene
// stock: priceCart comprobó la disponibilidad y el pago la vuelve a comprobar
// antes de crear la venta.
func (uc *CreateCheckoutUseCase) newCheckout(
	ctx context.Context,
	input sale.ConfirmInput,
	cart pricedCart,
	ids []int64,
	now time.Time,
	kind string,
	chargeTotal int64,
	presaleItems []sale.ProductItem,
	presaleTotal, presalePaid int64,
	checkoutProductItems []sale.ProductItem,
) (sale.CheckoutIntent, error) {
	intent := sale.CheckoutIntent{
		Reference:      newPaymentReference(now),
		UserID:         input.UserID,
		Kind:           kind,
		TotalCOP:       chargeTotal,
		TotalUSD:       cart.totalUSD,
		ShippingCOP:    cart.shippingCOP,
		ShippingUSD:    cart.shippingUSD,
		Fulfillment:    input.Fulfillment,
		Address:        input.Address,
		City:           input.City,
		Phone:          input.Phone,
		PaymentMethod:  sale.PaymentBold,
		Items:          cart.items,
		ReservationIDs: ids,
		ExpiresAt:      now.Add(time.Duration(uc.holdMinutes) * time.Minute),

		ProductItems:          checkoutProductItems,
		ProductReservationIDs: input.ProductReservationIDs,
		PresaleItems:          presaleItems,
		PresaleTotalCOP:       presaleTotal,
		PresalePaidCOP:        presalePaid,
	}
	return uc.sales.CreateCheckout(ctx, intent)
}

// checkoutRequest arma los datos que viaja a la pasarela. La firma de integridad
// la calcula el adaptador con la llave secreta, que nunca sale del backend.
func (uc *CreateCheckoutUseCase) checkoutRequest(c sale.CheckoutIntent, input sale.ConfirmInput) payment.CheckoutRequest {
	redirection := uc.redirectionURL()
	return payment.CheckoutRequest{
		Reference:      c.Reference,
		AmountCOP:      c.TotalCOP,
		Description:    "Pedido " + c.Reference,
		RedirectionURL: redirection,
		// Si el cliente abandona en la pasarela, vuelve al carrito, que es
		// donde puede reintentar el pago.
		OriginURL:  redirection,
		ExpiresAt:  c.ExpiresAt,
		PayerEmail: input.PayerEmail,
		PayerName:  input.PayerName,
		PayerPhone: c.Phone,
		Address:    c.Address,
		City:       c.City,
	}
}

// redirectionURL es a dónde vuelve el cliente tras pagar: el carrito del
// frontend, con la referencia del checkout para poder validar el pago.
func (uc *CreateCheckoutUseCase) redirectionURL() string {
	return strings.TrimRight(uc.frontendURL, "/") + cartPath
}

// sameReservations compara dos conjuntos de reservas de carrito sin importar el
// orden en que llegaron.
func sameReservations(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	x := slices.Clone(a)
	y := slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
