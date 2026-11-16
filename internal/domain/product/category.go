package product

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Categorías personalizadas por juego. Cada juego define grupos (Formato,
// Expansión, Tipo de producto…) y cada grupo sus valores (Commander, Reality
// Fracture…). En /productos el filtro es OR dentro de un grupo y AND entre
// grupos, y la URL usa el slug del grupo como clave, así que los slugs son
// parte del contrato público: cambiarlos rompe los enlaces compartidos.

const (
	MaxSlugLength         = 48
	MaxCategoryNameLength = 80
	// MaxCategorySectionLength acota la sección de un grupo (solo presentación).
	MaxCategorySectionLength = 60

	// MaxCategoriesPerProduct y MaxCategoryFilterValues acotan lo que llega del
	// cliente para que una petición no arme una consulta gigante.
	MaxCategoriesPerProduct = 50
	MaxCategoryFilterGroups = 20
	MaxCategoryFilterValues = 50
)

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// reservedGroupSlugs son las claves fijas de la URL de /productos. Un grupo
// con uno de estos slugs chocaría con el filtro de búsqueda, juego, idioma,
// stock, orden o página.
var reservedGroupSlugs = map[string]bool{
	"q": true, "game": true, "juego": true, "language": true, "idioma": true,
	"stock": true, "sort": true, "orden": true, "page": true, "pagina": true,
	"limit": true, "offset": true, "status": true, "sold_out": true, "cat": true,
}

var (
	ErrCategoryGroupNotFound = errors.New("grupo de categorías no encontrado")
	ErrCategoryNotFound      = errors.New("categoría no encontrada")
	// ErrCategorySlugTaken se devuelve cuando ya hay un grupo (en el juego) o
	// un valor (en el grupo) con ese slug.
	ErrCategorySlugTaken = errors.New("el slug ya está en uso")
	// ErrCategoryMultiConflict impide pasar un grupo a un solo valor mientras
	// haya productos con varios valores de ese grupo.
	ErrCategoryMultiConflict = errors.New("hay productos con varios valores de este grupo: déjales uno antes de cambiarlo")
)

// Category es un valor dentro de un grupo.
type Category struct {
	ID       int64
	GroupID  int64
	Slug     string
	Name     string
	Position int
	Active   bool
	// ProductsCount solo se rellena en la lectura del panel.
	ProductsCount int
}

// CategoryGroup es un grupo de categorías de un juego, con sus valores.
type CategoryGroup struct {
	ID       int64
	GameID   int64
	Slug     string
	Name     string
	Multi    bool
	Position int
	Active   bool
	// Section junta grupos en un mismo desplegable de la tienda; los grupos con
	// el mismo texto forman la sección. Vacío = grupo suelto.
	Section    string
	Categories []Category
}

// ProductCategory es una categoría asignada a un producto, con su grupo.
// Active es falso si el valor o su grupo están desactivados: el panel la sigue
// viendo, el público no.
type ProductCategory struct {
	ID        int64
	Slug      string
	Name      string
	GroupID   int64
	GroupSlug string
	GroupName string
	Active    bool
}

// CategoryRef es lo mínimo de una categoría para validar una asignación.
type CategoryRef struct {
	ID         int64
	Name       string
	GroupID    int64
	GroupName  string
	GroupMulti bool
	// Game es el código normalizado del juego del grupo.
	Game string
}

// GroupInput son los datos editables de un grupo. En la edición, los campos
// vacíos o nil conservan el valor actual; en el alta, el slug vacío se genera
// desde el nombre.
type GroupInput struct {
	Name     string
	Slug     string
	Multi    *bool
	Position *int
	Active   *bool
	// Section nil = no tocar; "" = quitar el grupo de su sección.
	Section *string
}

// CategoryInput son los datos editables de un valor, con la misma regla.
type CategoryInput struct {
	Name     string
	Slug     string
	Position *int
	Active   *bool
}

// Slugify convierte un nombre en slug: "Reality Fracture" → "reality-fracture".
// Quita tildes y deja solo minúsculas, números y guiones. Es el mismo algoritmo
// que usa el front para sugerir el slug.
func Slugify(value string) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFD.String(strings.ToLower(value)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	slug := strings.TrimRight(b.String(), "-")
	if len(slug) > MaxSlugLength {
		slug = strings.TrimRight(slug[:MaxSlugLength], "-")
	}
	return slug
}

// ValidSlug indica si el slug tiene la forma admitida.
func ValidSlug(slug string) bool {
	return slug != "" && len(slug) <= MaxSlugLength && slugPattern.MatchString(slug)
}

func validateCategoryName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return name, errors.New("el nombre es requerido")
	}
	if utf8.RuneCountInString(name) > MaxCategoryNameLength {
		return name, fmt.Errorf("el nombre supera los %d caracteres", MaxCategoryNameLength)
	}
	return name, nil
}

func resolveSlug(slug, name string) (string, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if slug == "" {
		slug = Slugify(name)
	}
	if !ValidSlug(slug) {
		return slug, fmt.Errorf("el slug no es válido: usa minúsculas, números y guiones (máximo %d caracteres)", MaxSlugLength)
	}
	return slug, nil
}

// ValidateNew normaliza y valida un grupo nuevo.
func (in GroupInput) ValidateNew() (GroupInput, error) {
	name, err := validateCategoryName(in.Name)
	if err != nil {
		return in, err
	}
	in.Name = name
	if in.Slug, err = resolveSlug(in.Slug, in.Name); err != nil {
		return in, err
	}
	if reservedGroupSlugs[in.Slug] {
		return in, fmt.Errorf("el slug %q está reservado, elige otro", in.Slug)
	}
	if in.Section, err = normalizeSection(in.Section); err != nil {
		return in, err
	}
	return in, in.validatePosition()
}

// ApplyTo valida la edición y devuelve el grupo resultante.
func (in GroupInput) ApplyTo(g CategoryGroup) (CategoryGroup, error) {
	if strings.TrimSpace(in.Name) != "" {
		name, err := validateCategoryName(in.Name)
		if err != nil {
			return g, err
		}
		g.Name = name
	}
	if strings.TrimSpace(in.Slug) != "" {
		slug, err := resolveSlug(in.Slug, g.Name)
		if err != nil {
			return g, err
		}
		if reservedGroupSlugs[slug] {
			return g, fmt.Errorf("el slug %q está reservado, elige otro", slug)
		}
		g.Slug = slug
	}
	if err := in.validatePosition(); err != nil {
		return g, err
	}
	section, err := normalizeSection(in.Section)
	if err != nil {
		return g, err
	}
	if section != nil {
		g.Section = *section
	}
	if in.Multi != nil {
		g.Multi = *in.Multi
	}
	if in.Position != nil {
		g.Position = *in.Position
	}
	if in.Active != nil {
		g.Active = *in.Active
	}
	return g, nil
}

// normalizeSection recorta la sección y valida su largo. nil sigue siendo nil
// para que la edición distinga "no tocar" de "quitar".
func normalizeSection(s *string) (*string, error) {
	if s == nil {
		return nil, nil
	}
	v := strings.TrimSpace(*s)
	if utf8.RuneCountInString(v) > MaxCategorySectionLength {
		return nil, fmt.Errorf("la sección supera los %d caracteres", MaxCategorySectionLength)
	}
	return &v, nil
}

func (in GroupInput) validatePosition() error {
	if in.Position != nil && *in.Position < 0 {
		return errors.New("la posición no puede ser negativa")
	}
	return nil
}

// ValidateNew normaliza y valida un valor nuevo.
func (in CategoryInput) ValidateNew() (CategoryInput, error) {
	name, err := validateCategoryName(in.Name)
	if err != nil {
		return in, err
	}
	in.Name = name
	if in.Slug, err = resolveSlug(in.Slug, in.Name); err != nil {
		return in, err
	}
	if in.Position != nil && *in.Position < 0 {
		return in, errors.New("la posición no puede ser negativa")
	}
	return in, nil
}

// ApplyTo valida la edición y devuelve el valor resultante.
func (in CategoryInput) ApplyTo(c Category) (Category, error) {
	if strings.TrimSpace(in.Name) != "" {
		name, err := validateCategoryName(in.Name)
		if err != nil {
			return c, err
		}
		c.Name = name
	}
	if strings.TrimSpace(in.Slug) != "" {
		slug, err := resolveSlug(in.Slug, c.Name)
		if err != nil {
			return c, err
		}
		c.Slug = slug
	}
	if in.Position != nil {
		if *in.Position < 0 {
			return c, errors.New("la posición no puede ser negativa")
		}
		c.Position = *in.Position
	}
	if in.Active != nil {
		c.Active = *in.Active
	}
	return c, nil
}

// DedupeIDs quita repetidos conservando el orden.
func DedupeIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// ValidateCategoryAssignment comprueba que las categorías pedidas existan,
// sean del juego del producto y no pongan dos valores en un grupo de un solo
// valor. refs son las categorías encontradas en la base para esos ids.
func ValidateCategoryAssignment(game string, ids []int64, refs []CategoryRef) error {
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > MaxCategoriesPerProduct {
		return fmt.Errorf("la categoría: un producto admite máximo %d categorías", MaxCategoriesPerProduct)
	}
	game = NormalizeGameCode(game)
	if game == "" {
		return errors.New("la categoría requiere un juego: un producto sin juego no puede tener categorías")
	}
	byID := make(map[int64]CategoryRef, len(refs))
	for _, r := range refs {
		byID[r.ID] = r
	}
	perGroup := map[int64]int{}
	for _, id := range ids {
		ref, ok := byID[id]
		if !ok {
			return fmt.Errorf("la categoría %d no existe", id)
		}
		if NormalizeGameCode(ref.Game) != game {
			return fmt.Errorf("la categoría %q no pertenece al juego del producto", ref.Name)
		}
		perGroup[ref.GroupID]++
		if !ref.GroupMulti && perGroup[ref.GroupID] > 1 {
			return fmt.Errorf("la categoría: el grupo %q admite un solo valor", ref.GroupName)
		}
	}
	return nil
}

// ParseCategoryFilter interpreta los parámetros cat=grupo:valor1,valor2 del
// listado. Los slugs mal formados se descartan sin error (un enlace viejo no
// debe romper la página) y los grupos repetidos se fusionan.
func ParseCategoryFilter(raw []string) map[string][]string {
	out := map[string][]string{}
	for _, item := range raw {
		group, values, ok := strings.Cut(item, ":")
		group = strings.ToLower(strings.TrimSpace(group))
		if !ok || !ValidSlug(group) {
			continue
		}
		if _, exists := out[group]; !exists && len(out) >= MaxCategoryFilterGroups {
			continue
		}
		for _, v := range strings.Split(values, ",") {
			v = strings.ToLower(strings.TrimSpace(v))
			if ValidSlug(v) && len(out[group]) < MaxCategoryFilterValues && !contains(out[group], v) {
				out[group] = append(out[group], v)
			}
		}
		if len(out[group]) == 0 {
			delete(out, group)
		}
	}
	for g := range out {
		sort.Strings(out[g])
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
