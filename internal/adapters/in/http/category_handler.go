package http

import (
	"errors"
	"net/http"
	"strings"

	appProduct "trample-back/internal/application/product"
	"trample-back/internal/domain/product"
)

// CategoryHandler expone las categorías personalizadas de cada juego: lectura
// pública para los filtros de /productos y administración exclusiva del rol
// admin.
type CategoryHandler struct {
	uc *appProduct.CategoriesUseCase
}

// NewCategoryHandler construye el handler.
func NewCategoryHandler(uc *appProduct.CategoriesUseCase) *CategoryHandler {
	return &CategoryHandler{uc: uc}
}

type categoryResponse struct {
	ID       int64  `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Position int    `json:"position"`
	// Active y ProductsCount son solo para el panel.
	Active        *bool `json:"active,omitempty"`
	ProductsCount *int  `json:"products_count,omitempty"`
}

type categoryGroupResponse struct {
	ID       int64  `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Multi    bool   `json:"multi"`
	Position int    `json:"position"`
	Active   *bool  `json:"active,omitempty"`
	// Section va siempre, sin omitempty: el front distingue "sin sección" por "".
	Section    string             `json:"section"`
	Categories []categoryResponse `json:"categories"`
}

type gameCategoriesResponse struct {
	Game   string                  `json:"game"`
	Groups []categoryGroupResponse `json:"groups"`
}

func toCategoryResponse(c product.Category, admin bool) categoryResponse {
	resp := categoryResponse{ID: c.ID, Slug: c.Slug, Name: c.Name, Position: c.Position}
	if admin {
		resp.Active, resp.ProductsCount = &c.Active, &c.ProductsCount
	}
	return resp
}

func toCategoryGroupResponse(g product.CategoryGroup, admin bool) categoryGroupResponse {
	cats := make([]categoryResponse, 0, len(g.Categories))
	for _, c := range g.Categories {
		cats = append(cats, toCategoryResponse(c, admin))
	}
	resp := categoryGroupResponse{ID: g.ID, Slug: g.Slug, Name: g.Name, Multi: g.Multi, Position: g.Position, Section: g.Section, Categories: cats}
	if admin {
		resp.Active = &g.Active
	}
	return resp
}

// writeCategoryError traduce los errores del dominio. Los de validación son
// texto pensado para el admin y se muestran tal cual.
func writeCategoryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, appProduct.ErrGameNotFound),
		errors.Is(err, product.ErrCategoryGroupNotFound),
		errors.Is(err, product.ErrCategoryNotFound):
		Error(w, http.StatusNotFound, err.Error())
	case errors.Is(err, product.ErrCategorySlugTaken), errors.Is(err, product.ErrCategoryMultiConflict):
		Error(w, http.StatusConflict, err.Error())
	case isCategoryValidation(err):
		Error(w, http.StatusBadRequest, err.Error())
	default:
		internalError(w, err)
	}
}

func isCategoryValidation(err error) bool {
	msg := err.Error()
	for _, prefix := range []string{"el nombre", "el slug", "la sección", "la posición", "el orden"} {
		if strings.HasPrefix(msg, prefix) {
			return true
		}
	}
	return false
}

func (h *CategoryHandler) list(w http.ResponseWriter, r *http.Request, admin bool) {
	code, groups, err := h.uc.ListByGame(r.Context(), r.PathValue("code"), admin)
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	resp := gameCategoriesResponse{Game: code, Groups: make([]categoryGroupResponse, 0, len(groups))}
	for _, g := range groups {
		resp.Groups = append(resp.Groups, toCategoryGroupResponse(g, admin))
	}
	JSON(w, http.StatusOK, resp)
}

// ListPublic devuelve los grupos y valores activos de un juego.
//
//	@Router /games/{code}/categories [get]
func (h *CategoryHandler) ListPublic(w http.ResponseWriter, r *http.Request) { h.list(w, r, false) }

// ListAdmin devuelve todos los grupos y valores del juego, con active y
// products_count.
//
//	@Router /admin/games/{code}/categories [get]
func (h *CategoryHandler) ListAdmin(w http.ResponseWriter, r *http.Request) { h.list(w, r, true) }

type groupBody struct {
	Name     string  `json:"name"`
	Slug     string  `json:"slug"`
	Multi    *bool   `json:"multi"`
	Position *int    `json:"position"`
	Active   *bool   `json:"active"`
	Section  *string `json:"section"`
}

func (b groupBody) input() product.GroupInput {
	return product.GroupInput{Name: b.Name, Slug: b.Slug, Multi: b.Multi, Position: b.Position, Active: b.Active, Section: b.Section}
}

type categoryBody struct {
	Name     string `json:"name"`
	Slug     string `json:"slug"`
	Position *int   `json:"position"`
	Active   *bool  `json:"active"`
}

func (b categoryBody) input() product.CategoryInput {
	return product.CategoryInput{Name: b.Name, Slug: b.Slug, Position: b.Position, Active: b.Active}
}

type reorderBody struct {
	IDs []int64 `json:"ids"`
}

// CreateGroup crea un grupo en el juego. Sin slug se genera desde el nombre;
// sin multi el grupo admite varios valores.
//
//	@Router /admin/games/{code}/category-groups [post]
func (h *CategoryHandler) CreateGroup(w http.ResponseWriter, r *http.Request) {
	var body groupBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	g, err := h.uc.CreateGroup(r.Context(), r.PathValue("code"), body.input())
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	JSON(w, http.StatusCreated, toCategoryGroupResponse(g, true))
}

// UpdateGroup edita un grupo. Los campos omitidos se conservan.
//
//	@Router /admin/category-groups/{id} [put]
func (h *CategoryHandler) UpdateGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de grupo inválido")
		return
	}
	var body groupBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	g, err := h.uc.UpdateGroup(r.Context(), id, body.input())
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	JSON(w, http.StatusOK, toCategoryGroupResponse(g, true))
}

// DeleteGroup borra un grupo con sus valores y asignaciones.
//
//	@Router /admin/category-groups/{id} [delete]
func (h *CategoryHandler) DeleteGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de grupo inválido")
		return
	}
	if err := h.uc.DeleteGroup(r.Context(), id); err != nil {
		writeCategoryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ReorderGroups ordena los grupos de un juego: {"ids": [3, 1, 2]}.
//
//	@Router /admin/category-groups/reorder [patch]
func (h *CategoryHandler) ReorderGroups(w http.ResponseWriter, r *http.Request) {
	var body reorderBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	if err := h.uc.ReorderGroups(r.Context(), body.IDs); err != nil {
		writeCategoryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CreateCategory crea un valor en el grupo.
//
//	@Router /admin/category-groups/{id}/categories [post]
func (h *CategoryHandler) CreateCategory(w http.ResponseWriter, r *http.Request) {
	groupID, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de grupo inválido")
		return
	}
	var body categoryBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	c, err := h.uc.CreateCategory(r.Context(), groupID, body.input())
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	JSON(w, http.StatusCreated, toCategoryResponse(c, true))
}

// ReorderCategories ordena los valores de un grupo: {"ids": [5, 4]}.
//
//	@Router /admin/category-groups/{id}/categories/reorder [patch]
func (h *CategoryHandler) ReorderCategories(w http.ResponseWriter, r *http.Request) {
	groupID, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de grupo inválido")
		return
	}
	var body reorderBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	if err := h.uc.ReorderCategories(r.Context(), groupID, body.IDs); err != nil {
		writeCategoryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// UpdateCategory edita un valor. Los campos omitidos se conservan.
//
//	@Router /admin/categories/{id} [put]
func (h *CategoryHandler) UpdateCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de categoría inválido")
		return
	}
	var body categoryBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	c, err := h.uc.UpdateCategory(r.Context(), id, body.input())
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	JSON(w, http.StatusOK, toCategoryResponse(c, true))
}

// DeleteCategory borra un valor y sus asignaciones.
//
//	@Router /admin/categories/{id} [delete]
func (h *CategoryHandler) DeleteCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de categoría inválido")
		return
	}
	if err := h.uc.DeleteCategory(r.Context(), id); err != nil {
		writeCategoryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
