// Package product reúne los casos de uso del módulo de productos propios de la
// tienda. Es independiente del catálogo de cartas: tiene sus propios puertos y
// no comparte tablas con listings ni variantes.
package product

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"trample-back/internal/domain/catalog"
	"trample-back/internal/domain/product"
	"trample-back/internal/domain/sale"
	"trample-back/internal/ports/out"
)

// GameLookup comprueba que un código de juego exista. GameRepository lo
// implementa; en pruebas basta un fake pequeño.
type GameLookup interface {
	GetByCode(ctx context.Context, code string) (catalog.Game, error)
}

// PresaleAvailabilityStore conecta la conversión de productos con los pedidos
// que compraron esas preventas.
type PresaleAvailabilityStore interface {
	MarkPresaleItemsReady(ctx context.Context, productIDs []int64) ([]int64, error)
	FindByID(ctx context.Context, id int64) (sale.Sale, error)
}

// PresaleAvailabilityNotifier avisa al comprador que su preventa ya está
// disponible. PurchaseNotifier lo implementa.
type PresaleAvailabilityNotifier interface {
	PresaleAvailable(sale.Sale)
}

// ManageUseCase es la administración de productos que hace el admin desde el
// panel: alta, edición, ocultar/publicar, borrar y gestionar las fotos.
type ManageUseCase struct {
	repo       out.ProductRepository
	games      GameLookup
	presales   PresaleAvailabilityStore
	presaleMsg PresaleAvailabilityNotifier
}

// NewManageUseCase construye el caso de uso. Sin WithGames no se comprueba la
// existencia del juego (útil en pruebas y en usos sin catálogo).
func NewManageUseCase(repo out.ProductRepository) *ManageUseCase {
	return &ManageUseCase{repo: repo}
}

// WithGames conecta la tabla de juegos para rechazar códigos inexistentes.
func (uc *ManageUseCase) WithGames(games GameLookup) *ManageUseCase {
	uc.games = games
	return uc
}

// WithPresaleAvailability conecta la conversión de preventas con los pedidos.
// Sin esto la conversión funciona igual, pero no se marcan las líneas como
// listas ni se avisa a los compradores.
func (uc *ManageUseCase) WithPresaleAvailability(store PresaleAvailabilityStore, notifier PresaleAvailabilityNotifier) *ManageUseCase {
	uc.presales = store
	uc.presaleMsg = notifier
	return uc
}

// notifyPresaleReady marca las líneas que ya pueden despacharse y avisa a cada
// comprador. Los errores se registran, pero no revierten la conversión: el
// producto ya es venta general y el aviso puede reintentarse en otra pasada.
func (uc *ManageUseCase) notifyPresaleReady(ctx context.Context, productIDs []int64) {
	if uc.presales == nil || uc.presaleMsg == nil || len(productIDs) == 0 {
		return
	}
	saleIDs, err := uc.presales.MarkPresaleItemsReady(ctx, productIDs)
	if err != nil {
		slog.Error("preventa: marcar pedidos disponibles", slog.Any("product_ids", productIDs), slog.Any("error", err))
		return
	}
	for _, id := range saleIDs {
		s, err := uc.presales.FindByID(ctx, id)
		if err != nil {
			slog.Error("preventa: cargar pedido para avisar", slog.Int64("sale_id", id), slog.Any("error", err))
			continue
		}
		uc.presaleMsg.PresaleAvailable(s)
	}
}

// validateGame comprueba que el juego exista cuando está configurado el
// catálogo. Así un juego recién creado desde Productos ya se puede asignar.
func (uc *ManageUseCase) validateGame(ctx context.Context, game string) error {
	if game == "" || uc.games == nil {
		return nil
	}
	if _, err := uc.games.GetByCode(ctx, game); err != nil {
		return fmt.Errorf("el juego %q no existe: créalo primero en Juegos", game)
	}
	return nil
}

// CreateInput es el alta tal como llega del formulario, antes de validarse.
type CreateInput struct {
	Title       string
	Description string
	PriceCOP    int64
	Stock       int
	// Status vacío equivale a publicado.
	Status   string
	Language string
	Game     string
	// Tipo de producto y configuración de preventa.
	SaleType             string
	PresaleStartAt       *time.Time
	UserLimit            *int
	AllowsPartialPayment bool
	AllowsStoreCredit    bool
	// CategoryIDs son las categorías del juego; nil = ninguna.
	CategoryIDs *[]int64
	// ImageURLs y Uploads se mezclan: en total no pueden pasar de MaxImages. Se
	// adjuntan en este orden, URLs primero; la primera queda como principal.
	ImageURLs []string
	Uploads   []catalog.ImageUpload
}

// Create valida, guarda el producto y adjunta sus fotos.
//
// El orden importa: toda la validación (incluidas las URLs y el tope de fotos)
// ocurre antes de escribir, para no dejar un producto a medias por un dato malo.
// Si una foto falla después de crear el producto se devuelve el producto junto
// con ErrImageAttachment: el alta no es idempotente y reenviar el formulario lo
// duplicaría, así que el handler responde 422 con el producto ya creado y el
// front solo debe volver a subir la foto que falló.
func (uc *ManageUseCase) Create(ctx context.Context, adminID string, in CreateInput) (product.Product, error) {
	if adminID == "" {
		return product.Product{}, errors.New("no se pudo identificar al administrador que crea el producto")
	}
	valid, err := product.Input{
		Title:                in.Title,
		Description:          in.Description,
		PriceCOP:             in.PriceCOP,
		Stock:                in.Stock,
		Language:             in.Language,
		Game:                 in.Game,
		SaleType:             in.SaleType,
		PresaleStartAt:       in.PresaleStartAt,
		UserLimit:            in.UserLimit,
		AllowsPartialPayment: in.AllowsPartialPayment,
		AllowsStoreCredit:    in.AllowsStoreCredit,
		CategoryIDs:          in.CategoryIDs,
	}.Validate()
	if err != nil {
		return product.Product{}, err
	}
	if err := uc.validateGame(ctx, valid.Game); err != nil {
		return product.Product{}, err
	}

	status := in.Status
	if status == "" {
		status = product.StatusActive
	}
	if !product.ValidStatus(status) {
		return product.Product{}, fmt.Errorf("estado inválido: usa %q o %q", product.StatusActive, product.StatusHidden)
	}

	if len(in.ImageURLs)+len(in.Uploads) > product.MaxImages {
		return product.Product{}, product.ErrTooManyImages
	}
	for _, u := range in.ImageURLs {
		if err := product.ValidateImageURL(u); err != nil {
			return product.Product{}, err
		}
	}

	created, err := uc.repo.Create(ctx, adminID, valid, status)
	if err != nil {
		return product.Product{}, err
	}

	for _, u := range in.ImageURLs {
		if _, err := uc.repo.AddImageURL(ctx, created.ID, u); err != nil {
			return uc.withImages(ctx, created), fmt.Errorf("%w: %v", product.ErrImageAttachment, err)
		}
	}
	for _, up := range in.Uploads {
		if _, err := uc.repo.AddImageUpload(ctx, created.ID, up); err != nil {
			return uc.withImages(ctx, created), fmt.Errorf("%w: %v", product.ErrImageAttachment, err)
		}
	}
	return uc.withImages(ctx, created), nil
}

// withImages relee el producto para devolverlo con las fotos que sí quedaron.
func (uc *ManageUseCase) withImages(ctx context.Context, p product.Product) product.Product {
	if fresh, err := uc.repo.GetByID(ctx, p.ID); err == nil {
		return fresh
	}
	return p
}

// Update reemplaza los datos editables. Con CategoryIDs nil las categorías no
// se tocan, salvo las que dejen de ser del juego.
func (uc *ManageUseCase) Update(ctx context.Context, id int64, in product.Input) (product.Product, error) {
	valid, err := in.Validate()
	if err != nil {
		return product.Product{}, err
	}
	if err := uc.validateGame(ctx, valid.Game); err != nil {
		return product.Product{}, err
	}
	updated, err := uc.repo.Update(ctx, id, valid)
	if err != nil {
		return product.Product{}, err
	}
	uc.notifyPresaleReady(ctx, []int64{id})
	return updated, nil
}

// BulkUpdate aplica estado, juego y/o categorías a los productos
// seleccionados. Un puntero nil o una lista vacía deja ese campo intacto; game
// vacío quita la clasificación.
func (uc *ManageUseCase) BulkUpdate(ctx context.Context, in product.BulkUpdate) (product.BulkResult, error) {
	in.IDs = product.DedupeIDs(in.IDs)
	if len(in.IDs) == 0 {
		return product.BulkResult{}, errors.New("selecciona al menos un producto")
	}
	if len(in.IDs) > 200 {
		return product.BulkResult{}, errors.New("selecciona máximo 200 productos a la vez")
	}
	if in.Status != nil {
		if !product.ValidStatus(*in.Status) {
			return product.BulkResult{}, fmt.Errorf("estado inválido: usa %q o %q", product.StatusActive, product.StatusHidden)
		}
	}
	if in.Game != nil {
		normalized := product.NormalizeGameCode(*in.Game)
		if !product.ValidGame(normalized) {
			return product.BulkResult{}, fmt.Errorf("el código de juego no es válido")
		}
		if err := uc.validateGame(ctx, normalized); err != nil {
			return product.BulkResult{}, err
		}
		in.Game = &normalized
	}
	in.AddCategoryIDs = product.DedupeIDs(in.AddCategoryIDs)
	in.RemoveCategoryIDs = product.DedupeIDs(in.RemoveCategoryIDs)
	if len(in.AddCategoryIDs) > product.MaxCategoriesPerProduct || len(in.RemoveCategoryIDs) > product.MaxCategoriesPerProduct {
		return product.BulkResult{}, fmt.Errorf("la categoría: envía máximo %d categorías a la vez", product.MaxCategoriesPerProduct)
	}
	return uc.repo.BulkUpdate(ctx, in)
}

// ConvertPresales pasa las preventas seleccionadas a venta general.
func (uc *ManageUseCase) ConvertPresales(ctx context.Context, ids []int64) (int, error) {
	ids = product.DedupeIDs(ids)
	if len(ids) == 0 {
		return 0, errors.New("selecciona al menos una preventa")
	}
	if len(ids) > 200 {
		return 0, errors.New("selecciona máximo 200 productos a la vez")
	}
	updated, err := uc.repo.ConvertPresales(ctx, ids)
	if err != nil {
		return 0, err
	}
	uc.notifyPresaleReady(ctx, ids)
	return updated, nil
}

// SetStatus oculta o publica el producto.
func (uc *ManageUseCase) SetStatus(ctx context.Context, id int64, status string) (product.Product, error) {
	if !product.ValidStatus(status) {
		return product.Product{}, fmt.Errorf("estado inválido: usa %q o %q", product.StatusActive, product.StatusHidden)
	}
	return uc.repo.SetStatus(ctx, id, status)
}

// Delete borra el producto; si ya tiene ventas devuelve product.ErrHasSales.
func (uc *ManageUseCase) Delete(ctx context.Context, id int64) error {
	return uc.repo.Delete(ctx, id)
}

// AddImageURL añade una foto por URL.
func (uc *ManageUseCase) AddImageURL(ctx context.Context, productID int64, url string) (product.Image, error) {
	if err := product.ValidateImageURL(url); err != nil {
		return product.Image{}, err
	}
	return uc.repo.AddImageURL(ctx, productID, url)
}

// AddImageUpload añade una foto subida como archivo.
func (uc *ManageUseCase) AddImageUpload(ctx context.Context, productID int64, upload catalog.ImageUpload) (product.Image, error) {
	return uc.repo.AddImageUpload(ctx, productID, upload)
}

// RemoveImage quita una foto.
func (uc *ManageUseCase) RemoveImage(ctx context.Context, productID, imageID int64) error {
	return uc.repo.RemoveImage(ctx, productID, imageID)
}
