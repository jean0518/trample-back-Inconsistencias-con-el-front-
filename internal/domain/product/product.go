// Package product modela los productos propios de la tienda que no son cartas
// sueltas (cajas de sobres, sobres, mazos, fundas, etc.).
//
// Es un módulo deliberadamente separado del catálogo de cartas: no hay
// expansiones, variantes, idiomas ni propietarios. Un producto es un título,
// una descripción opcional, un precio en COP, un stock y hasta cinco fotos.
package product

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxImages es el máximo de fotos por producto.
	MaxImages = 5

	// MaxTitleLength y MaxDescriptionLength acotan los textos libres para que
	// un valor a mano no engorde la base ni rompa las tarjetas del catálogo.
	MaxTitleLength       = 200
	MaxDescriptionLength = 5000

	// MaxPriceCOP evita un cero de más al digitar el precio. Es un tope de
	// cordura, no una regla de negocio.
	MaxPriceCOP int64 = 100_000_000

	// MaxStock es el techo de unidades por producto, por la misma razón.
	MaxStock = 100_000

	StatusActive = "active"
	StatusHidden = "hidden"

	// Tipos de producto. La preventa permite límite por usuario y fecha de
	// inicio; la venta general no tiene límite.
	SaleTypeGeneral = "general"
	SaleTypePresale = "presale"

	// Códigos base de los juegos conocidos. La lista de juegos vive en la tabla
	// `games` y el admin puede crear más: estas constantes solo documentan los
	// históricos y se usan en pruebas.
	GameMagic     = "mtg"
	GamePokemon   = "pokemon"
	GameRiftbound = "riftbound"

	// maxGameCodeLength acota el código de juego usado al crear/editar productos.
	maxGameCodeLength = 32
)

// gameCodePattern admite los códigos nuevos (minúsculas, números, guion y
// guion bajo). La existencia real se valida contra la tabla games en el caso de
// uso de administración.
var gameCodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

var legacyGameAliases = map[string]string{
	"magic": GameMagic,
}

// NormalizeGameCode deja el código en la forma que usan el catálogo y los
// filtros (minúsculas) y traduce alias históricos como "magic" a "mtg".
func NormalizeGameCode(game string) string {
	code := strings.ToLower(strings.TrimSpace(game))
	if alias, ok := legacyGameAliases[code]; ok {
		return alias
	}
	return code
}

var (
	ErrNotFound          = errors.New("producto no encontrado")
	ErrImageNotFound     = errors.New("imagen del producto no encontrada")
	ErrTooManyImages     = fmt.Errorf("un producto admite máximo %d fotos", MaxImages)
	ErrHasSales          = errors.New("el producto tiene ventas: ocúltalo en vez de borrarlo")
	ErrInsufficientStock = errors.New("stock insuficiente para reservar")
	ErrUserLimitExceeded = errors.New("límite de unidades por usuario alcanzado")
	ErrHidden            = errors.New("el producto no está disponible")
	// ErrImageAttachment indica que el producto se guardó pero alguna foto no.
	// Es un caso aparte de propósito: el alta no es idempotente (dos productos
	// pueden llamarse igual), así que reenviar el formulario lo duplicaría y el
	// handler responde 422 devolviendo el producto ya creado.
	ErrImageAttachment = errors.New("el producto se guardó pero una foto falló")
)

// Image es una foto del producto. Position 1 es la principal.
type Image struct {
	ID       int64  `json:"id"`
	Position int    `json:"position"`
	URL      string `json:"url"`
}

// Product es un producto de la tienda con su disponibilidad calculada.
type Product struct {
	ID          int64
	Title       string
	Description string
	PriceCOP    int64
	// Stock son las unidades totales del producto; Reserved las que hoy sostienen
	// carritos o pagos en curso. Available es lo realmente comprable.
	Stock    int
	Reserved int
	Status   string
	Language string
	// Game clasifica el producto por juego (magic, pokemon, riftbound). Vacío
	// significa sin especificar.
	Game string
	// SaleType es "general" o "presale". PresaleStartAt y UserLimit solo
	// aplican a las preventas. PresaleConvertedAt queda como historial cuando
	// se pasa manualmente a venta general.
	SaleType             string
	PresaleStartAt       *time.Time
	UserLimit            *int
	AllowsPartialPayment bool
	AllowsStoreCredit    bool
	PresaleConvertedAt   *time.Time
	Images               []Image
	// Categories son las categorías del juego asignadas, ordenadas por grupo.
	Categories []ProductCategory
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Available devuelve las unidades que un cliente puede reservar ahora mismo.
func (p Product) Available() int {
	if n := p.Stock - p.Reserved; n > 0 {
		return n
	}
	return 0
}

// SoldOut indica que no queda nada comprable. Se deriva y no se guarda: el
// estado "Agotado" cambia solo con cada reserva, venta o reposición.
func (p Product) SoldOut() bool {
	return p.Available() == 0
}

// Input son los datos editables de un producto.
type Input struct {
	Title       string
	Description string
	PriceCOP    int64
	Stock       int
	Language    string
	Game        string
	// SaleType vacío equivale a venta general.
	SaleType       string
	PresaleStartAt *time.Time
	// UserLimit nil = sin límite. Solo se usa en preventas.
	UserLimit *int
	// AllowsPartialPayment solo puede activarse en preventas.
	AllowsPartialPayment bool
	// AllowsStoreCredit marca que una recogida de este producto se puede
	// entregar a crédito en tienda.
	AllowsStoreCredit bool
	// CategoryIDs reemplaza el conjunto completo de categorías. nil = no se
	// tocan (en la edición solo se quitan las que dejen de ser del juego).
	CategoryIDs *[]int64
}

// Validate normaliza (recorta espacios) y valida el producto.
func (in Input) Validate() (Input, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	in.Game = NormalizeGameCode(in.Game)
	in.Language = strings.TrimSpace(in.Language)
	if in.SaleType == "" {
		in.SaleType = SaleTypeGeneral
	}
	if !ValidSaleType(in.SaleType) {
		return in, fmt.Errorf("tipo de producto inválido: usa %q o %q", SaleTypeGeneral, SaleTypePresale)
	}
	if in.SaleType == SaleTypeGeneral {
		in.PresaleStartAt = nil
		in.UserLimit = nil
		in.AllowsPartialPayment = false
	} else {
		// Toda preventa acepta abono parcial: no es una opción del admin.
		in.AllowsPartialPayment = true
		if in.PresaleStartAt == nil {
			return in, errors.New("la fecha de inicio es requerida para una preventa")
		}
		if in.UserLimit != nil && (*in.UserLimit <= 0 || *in.UserLimit > MaxStock) {
			return in, fmt.Errorf("el límite por usuario debe ser mayor a 0 y menor o igual a %d", MaxStock)
		}
	}

	if !ValidGame(in.Game) {
		return in, fmt.Errorf("el código de juego no es válido: usa minúsculas, números, guion o guion bajo (máximo %d caracteres)", maxGameCodeLength)
	}
	if in.Title == "" {
		return in, errors.New("el título es requerido")
	}
	if utf8.RuneCountInString(in.Title) > MaxTitleLength {
		return in, fmt.Errorf("el título supera los %d caracteres", MaxTitleLength)
	}
	if utf8.RuneCountInString(in.Description) > MaxDescriptionLength {
		return in, fmt.Errorf("la descripción supera los %d caracteres", MaxDescriptionLength)
	}
	if in.PriceCOP <= 0 {
		return in, errors.New("el precio debe ser mayor a 0")
	}
	if in.PriceCOP > MaxPriceCOP {
		return in, fmt.Errorf("el precio supera el máximo de %d COP", MaxPriceCOP)
	}
	if in.Stock < 0 {
		return in, errors.New("el stock no puede ser negativo")
	}
	if in.Stock > MaxStock {
		return in, fmt.Errorf("el stock supera el máximo de %d unidades", MaxStock)
	}
	if in.CategoryIDs != nil {
		ids := DedupeIDs(*in.CategoryIDs)
		if len(ids) > 0 && in.Game == "" {
			return in, errors.New("la categoría requiere un juego: un producto sin juego no puede tener categorías")
		}
		in.CategoryIDs = &ids
	}
	return in, nil
}

// BulkUpdate son los cambios en bloque del panel. Los punteros nil y las
// listas vacías dejan ese campo intacto.
type BulkUpdate struct {
	IDs               []int64
	Status            *string
	Game              *string
	AddCategoryIDs    []int64
	RemoveCategoryIDs []int64
}

// BulkResult cuenta los productos actualizados. Skipped son los que no
// recibieron alguna categoría por ser de otro juego.
type BulkResult struct {
	Updated int
	Skipped []int64
}

// ValidStatus indica si el estado es uno de los dos admitidos.
func ValidStatus(status string) bool {
	return status == StatusActive || status == StatusHidden
}

// ValidSaleType indica si el tipo de producto es uno de los dos admitidos.
func ValidSaleType(saleType string) bool {
	return saleType == SaleTypeGeneral || saleType == SaleTypePresale
}

// ValidGame valida la forma del código de juego. Vacío es válido y significa
// "sin especificar". La existencia del juego se comprueba en la capa de
// aplicación contra la tabla games, porque el admin puede crear juegos nuevos.
func ValidGame(game string) bool {
	game = NormalizeGameCode(game)
	if game == "" {
		return true
	}
	if len(game) > maxGameCodeLength {
		return false
	}
	return gameCodePattern.MatchString(game)
}

// ListFilter acota el listado. IncludeHidden es solo para el panel admin.
type ListFilter struct {
	Query         string
	IncludeHidden bool
	Game          string
	Status        string
	Language      string
	// SoldOut filtra por disponibilidad. nil = sin filtro; true = agotados;
	// false = con stock.
	SoldOut *bool
	// SaleType filtra por tipo de producto (general | presale).
	SaleType string
	// MinPrice y MaxPrice filtran por precio final en COP. 0 = sin límite.
	MinPrice int64
	MaxPrice int64
	// Sort ordena el listado: relevance (por defecto), price-asc, price-desc,
	// name o newest.
	Sort string
	// Categories filtra por slug de grupo → slugs de valores (OR dentro del
	// grupo, AND entre grupos). Solo aplica con Game, porque los slugs son por
	// juego; los grupos o valores desconocidos se ignoran.
	Categories map[string][]string
	Limit      int
	Offset     int
}

const (
	DefaultListLimit = 24
	MaxListLimit     = 100
)

// Normalize aplica los límites de paginación.
func (f ListFilter) Normalize() ListFilter {
	f.Query = strings.TrimSpace(f.Query)
	f.Sort = strings.TrimSpace(f.Sort)
	if f.Limit <= 0 {
		f.Limit = DefaultListLimit
	}
	if f.Limit > MaxListLimit {
		f.Limit = MaxListLimit
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	return f
}

// ValidateImageURL comprueba que la URL de una foto tenga una forma que el
// navegador pueda cargar. Se valida antes de tocar la base para no dejar un
// producto creado con una foto inalcanzable.
func ValidateImageURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("la URL de la imagen está vacía")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("la URL de la imagen no es válida: %w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("la URL de la imagen debe empezar por http:// o https://")
	}
	return nil
}
