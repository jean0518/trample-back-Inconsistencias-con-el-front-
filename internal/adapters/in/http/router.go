package http

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/httprate"
	"trample-back/internal/domain/auth"
)

type Handlers struct {
	Auth              *AuthHandler
	Games             *GamesHandler
	Catalog           *CatalogHandler
	Pokemon           *PokemonHandler
	Magic             *MagicHandler
	Riftbound         *RiftboundHandler
	Listings          *ListingHandler
	Owners            *OwnerHandler
	Cart              *CartHandler
	Sales             *SaleHandler
	AdminUsers        *AdminUserHandler
	AdminReservations *AdminReservationHandler
	Dashboard         *DashboardHandler
	Webhook           *WebhookHandler
	Payments          *BoldWebhookHandler
	Inventory         *InventoryHandler
	Products          *ProductHandler
	Categories        *CategoryHandler
	ProductCart       *ProductCartHandler
	AuthMiddleware    *AuthMiddleware
	AllowedOrigins    []string
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-XSS-Protection", "0")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

func corsMiddleware(allowedOrigins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[o] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if _, ok := allowed[origin]; ok {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			}
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			// Los listados paginados devuelven el total en este header; sin
			// exponerlo, el navegador no deja que el frontend lo lea.
			w.Header().Set("Access-Control-Expose-Headers", "X-Total-Count")

			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func NewRouter(h Handlers) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(securityHeadersMiddleware)
	r.Use(corsMiddleware(h.AllowedOrigins))
	r.Use(httprate.LimitByIP(100, time.Minute))

	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Webhooks externos — sin auth JWT, la firma HMAC actúa como control de acceso
	r.Post("/webhooks/scrydex", h.Webhook.HandleScrydex)
	r.Post("/webhooks/bold", h.Payments.HandleBold)

	r.Get("/games", h.Games.List)
	// Categorías activas del juego para los filtros de /productos.
	r.Get("/games/{code}/categories", h.Categories.ListPublic)
	r.Get("/expansions", h.Games.ListExpansions)

	// Frontales de las cartas que el staff subió como archivo. Es público por la
	// misma razón que /expansions: el catálogo es público y una imagen no debe
	// dejar de cargar porque la carta esté pausada.

	// Productos propios de la tienda (módulo separado de las cartas). Públicos:
	// solo devuelven los publicados; los ocultos no existen para el cliente.
	r.Get("/products", h.Products.List)
	r.Get("/products/{id}", h.Products.Get)

	r.Route("/auth", func(r chi.Router) {
		r.Use(httprate.LimitByIP(10, time.Minute))
		r.Post("/register", h.Auth.Register)
		r.Post("/login", h.Auth.Login)
		r.Post("/logout", h.Auth.Logout)
		r.Get("/verify-email", h.Auth.VerifyEmail)
		r.Post("/forgot-password", h.Auth.ForgotPassword)
		r.Get("/reset-password/validate", h.Auth.ValidateResetToken)
		r.Post("/reset-password", h.Auth.ResetPassword)
		r.With(h.AuthMiddleware.RequireAuth).Post("/resend-verification", h.Auth.ResendVerification)
		r.With(h.AuthMiddleware.RequireAuth).Get("/me", h.Auth.Me)
		r.With(h.AuthMiddleware.RequireAuth).Put("/phone", h.Auth.UpdatePhone)
	})

	// Scrydex — consultas en vivo a la API externa (staff con panel inventario)
	r.Route("/scrydex", func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		r.Use(h.AuthMiddleware.RequireStaff)
		r.Use(h.AuthMiddleware.RequirePermission(auth.PermInventario))
		r.Route("/pokemon", func(r chi.Router) {
			r.Post("/cards", h.Pokemon.Search)
			r.Post("/cards/price-by-language", h.Pokemon.PriceByLanguage)
			r.Post("/cards/{id}", h.Pokemon.FetchOne)
		})
		r.Route("/magic", func(r chi.Router) {
			r.Post("/cards", h.Magic.Search)
			r.Post("/cards/price-by-language", h.Magic.PriceByLanguage)
			r.Post("/cards/{id}", h.Magic.FetchOne)
		})

		r.Route("/riftbound", func(r chi.Router) {
			r.Post("/cards", h.Riftbound.Search)
			r.Post("/cards/{id}", h.Riftbound.FetchOne)
		})
	})

	// Catalog — consultas a la DB local
	r.Route("/catalog", func(r chi.Router) {
		r.Get("/cards", h.Catalog.ListCards)
		r.Get("/cards/{id}", h.Catalog.GetCard)
		r.Route("/pokemon", func(r chi.Router) {
			r.Get("/expansions", h.Pokemon.ListExpansions)
		})
		r.Route("/magic", func(r chi.Router) {
			r.Get("/expansions", h.Magic.ListExpansions)
		})
		r.Route("/riftbound", func(r chi.Router) {
			r.Get("/expansions", h.Riftbound.ListExpansions)
		})
	})

	// Listings — inventario del vendedor autenticado
	r.Route("/listings", func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		r.Get("/", h.Listings.List)
		r.Post("/", h.Listings.Create)
		r.Put("/{id}", h.Listings.Edit)
		r.Patch("/{id}", h.Listings.UpdateStock)
		r.Delete("/{id}", h.Listings.Delete)
	})

	// Cart — carrito persistente; no aparta stock ni vence
	r.Route("/cart", func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		r.Get("/", h.Cart.GetCart)
		r.Post("/", h.Cart.AddToCart)
		r.Patch("/{id}", h.Cart.UpdateCartItem)
		r.Delete("/{id}", h.Cart.RemoveFromCart)

		// Carrito de productos: mismas reglas (persistente, sin reserva), rutas
		// aparte para no tocar el contrato del carrito de cartas.
		r.Get("/products", h.ProductCart.List)
		r.Post("/products", h.ProductCart.Add)
		r.Patch("/products/{id}", h.ProductCart.UpdateQuantity)
		r.Delete("/products/{id}", h.ProductCart.Remove)
	})

	// Sales — registro local de ventas/pedidos e historial
	r.Route("/sales", func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		// Ventas ya pagadas (efectivo o transferencia).
		r.Post("/", h.Sales.ConfirmSale)
		r.Get("/", h.Sales.ListSales)
		// Pago en línea: prepara el checkout de la pasarela. NO crea el pedido;
		// el pedido nace cuando la pasarela confirma que el pago entró.
		r.Post("/checkout", h.Sales.CreateCheckout)
		// Validación del pago: consulta a la pasarela y, si entró, crea el pedido.
		r.Post("/payment-status", h.Sales.CheckPaymentStatus)
		// El cliente pide cancelar su pedido de recogida; el staff decide.
		r.Post("/{id}/cancel-request", h.Sales.RequestPickupCancel)
	})

	// Reservas de preventa con pago parcial (cliente).
	r.With(h.AuthMiddleware.RequireAuth).Get("/presale-reservations", h.Sales.ListPresaleReservations)

	// Admin — sincronización e importación (todo el staff del panel)
	r.Route("/admin", func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		r.Use(h.AuthMiddleware.RequireStaff)

		r.With(h.AuthMiddleware.RequirePermission(auth.PermInventario)).
			Post("/cards/import-listing", h.Pokemon.ImportToListing)

		// Reservas de preventa con abonos (staff de inventario/tienda).
		r.With(h.AuthMiddleware.RequirePermission(auth.PermInventario)).
			Get("/presale-reservations", h.Sales.ListAdminPresaleReservations)
		r.With(h.AuthMiddleware.RequirePermission(auth.PermInventario)).
			Post("/presale-reservations/{id}/payments", h.Sales.RegisterPresalePayment)

		// Alta de inventario sin pasar por Scrydex. Acepta JSON o
		// multipart/form-data, según se mande la URL del frontal o un archivo.
		r.With(h.AuthMiddleware.RequirePermission(auth.PermInventario)).
			Post("/cards/manual-listing", h.Inventory.ManualListing)
		// Botón "+" del selector de expansión del formulario de alta manual.
		r.With(h.AuthMiddleware.RequirePermission(auth.PermInventario)).
			Post("/expansions", h.Inventory.CreateExpansion)
		// Juegos - panel propio. Inventario se mantiene por compatibilidad con
		// cuentas que ya gestionaban juegos desde allí.
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermJuegos, auth.PermInventario)).
			Get("/games", h.Games.ListAdmin)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermJuegos, auth.PermInventario)).
			Post("/games", h.Games.Create)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermJuegos, auth.PermInventario)).
			Put("/games/{id}", h.Games.Update)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermJuegos, auth.PermInventario)).
			Delete("/games/{id}", h.Games.Delete)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermJuegos, auth.PermInventario)).
			Post("/games/{id}/icon", h.Games.UploadIcon)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermJuegos, auth.PermInventario)).
			Post("/games/{id}/logo", h.Games.UploadLogo)

		r.Route("/owners", func(r chi.Router) {
			r.Use(h.AuthMiddleware.RequirePermission(auth.PermPropietarios))
			r.Get("/", h.Owners.List)
			r.Post("/", h.Owners.Create)
			r.Patch("/{id}", h.Owners.Update)
			r.Delete("/{id}", h.Owners.Delete)
		})

		r.With(h.AuthMiddleware.RequirePermission(auth.PermReservas)).
			Get("/reservation-logs", h.Cart.ListReservationLogs)
		r.With(h.AuthMiddleware.RequirePermission(auth.PermReservas)).
			Delete("/reservations/{kind}/{id}", h.AdminReservations.Release)
		r.Get("/sales", h.Sales.ListAdminSales)
		r.Get("/sales/counts", h.Sales.SaleCounts)
		// Pedidos de recogida en tienda: pagarlos en el local o cancelarlos.
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/mark-paid", h.Sales.MarkPickupPaid)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/cancel", h.Sales.CancelPickup)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Put("/sales/{id}", h.Sales.UpdateOrder)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/extend", h.Sales.ExtendPickup)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/credit", h.Sales.CreateStoreCredit)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Get("/credits", h.Sales.ListCredits)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Get("/credits/{id}", h.Sales.GetCredit)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/credits/{id}/payments", h.Sales.AddCreditPayment)
		// Cancelación solicitada por el cliente: aprobarla es /cancel.
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/reject-cancel", h.Sales.RejectPickupCancel)
		// Pedidos en revisión (pago tardío o con otro monto) y despacho.
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/confirm-review", h.Sales.ConfirmReview)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/ship", h.Sales.ShipOrder)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermPedidos)).
			Post("/sales/{id}/deliver", h.Sales.DeliverOrder)
		r.With(h.AuthMiddleware.RequireAnyPermission(auth.PermVentas, auth.PermResumen)).
			Get("/sales-stats", h.Sales.SalesStats)

		// Vista de resumen: una sola llamada con los KPI y los pedidos
		// recientes, en vez de varias consultas que el frontend debe contar.
		r.With(h.AuthMiddleware.RequirePermission(auth.PermResumen)).
			Get("/dashboard/summary", h.Dashboard.GetSummary)
		r.With(h.AuthMiddleware.RequirePermission(auth.PermVentas)).
			Get("/dashboard/sales-breakdown", h.Dashboard.GetSalesBreakdown)

		r.Get("/panels", h.AdminUsers.ListPanels)

		r.Route("/pokemon", func(r chi.Router) {
			r.Use(h.AuthMiddleware.RequirePermission(auth.PermInventario))
			r.Post("/expansions/sync", h.Pokemon.SyncExpansions)
			r.Put("/cards/{id}", h.Pokemon.RefreshCard)
			r.Delete("/cards/{id}", h.Pokemon.DeleteCard)
		})
		r.Route("/magic", func(r chi.Router) {
			r.Use(h.AuthMiddleware.RequirePermission(auth.PermInventario))
			r.Post("/expansions/sync", h.Magic.SyncExpansions)
			r.Post("/cards/import-listing", h.Magic.ImportToListing)
			r.Put("/cards/{id}", h.Magic.RefreshCard)
			r.Delete("/cards/{id}", h.Magic.DeleteCard)
		})
		r.Route("/riftbound", func(r chi.Router) {
			r.Use(h.AuthMiddleware.RequirePermission(auth.PermInventario))
			r.Post("/expansions/sync", h.Riftbound.SyncExpansions)
		})
	})

	// Admin — productos propios de la tienda (sellado). Staff con el panel
	// inventario, igual que las cartas; el admin siempre pasa.
	r.Route("/admin/products", func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		r.Use(h.AuthMiddleware.RequireStaff)
		r.Use(h.AuthMiddleware.RequirePermission(auth.PermInventario))
		r.Get("/", h.Products.ListAdmin)
		r.Post("/", h.Products.Create)
		r.Patch("/bulk", h.Products.BulkUpdate)
		r.Post("/presales/convert", h.Products.ConvertPresales)
		r.Get("/{id}", h.Products.GetAdmin)
		r.Put("/{id}", h.Products.Update)
		r.Patch("/{id}/status", h.Products.SetStatus)
		r.Delete("/{id}", h.Products.Delete)
		r.Post("/{id}/images", h.Products.AddImage)
		r.Delete("/{id}/images/{imageId}", h.Products.RemoveImage)
	})

	// Admin — categorías personalizadas por juego de los productos. Solo el rol
	// admin, igual que los productos. Van en el router raíz y no dentro de
	// /admin porque allí /games/{id} usa el id numérico y aquí es el código.
	r.Group(func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		r.Use(h.AuthMiddleware.RequireRole(auth.RoleAdmin))
		r.Get("/admin/games/{code}/categories", h.Categories.ListAdmin)
		r.Post("/admin/games/{code}/category-groups", h.Categories.CreateGroup)
		r.Patch("/admin/category-groups/reorder", h.Categories.ReorderGroups)
		r.Put("/admin/category-groups/{id}", h.Categories.UpdateGroup)
		r.Delete("/admin/category-groups/{id}", h.Categories.DeleteGroup)
		r.Post("/admin/category-groups/{id}/categories", h.Categories.CreateCategory)
		r.Patch("/admin/category-groups/{id}/categories/reorder", h.Categories.ReorderCategories)
		r.Put("/admin/categories/{id}", h.Categories.UpdateCategory)
		r.Delete("/admin/categories/{id}", h.Categories.DeleteCategory)
	})

	// Admin — gestión de usuarios colaborador/sup_colaborador
	r.Route("/admin/users", func(r chi.Router) {
		r.Use(h.AuthMiddleware.RequireAuth)
		r.Use(h.AuthMiddleware.RequireRole(auth.RoleAdmin))
		r.Get("/", h.AdminUsers.List)
		r.Post("/", h.AdminUsers.Create)
		r.Patch("/{id}", h.AdminUsers.Update)
		r.Patch("/{id}/status", h.AdminUsers.SetStatus)
		r.Delete("/{id}", h.AdminUsers.Delete)
	})

	return r
}
