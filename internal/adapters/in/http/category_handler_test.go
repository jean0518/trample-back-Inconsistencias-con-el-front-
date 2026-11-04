package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appProduct "trample-back/internal/application/product"
	"trample-back/internal/domain/catalog"
	"trample-back/internal/domain/product"
)

type stubGames map[string]catalog.Game

func (s stubGames) GetByCode(_ context.Context, code string) (catalog.Game, error) {
	if g, ok := s[code]; ok {
		return g, nil
	}
	return catalog.Game{}, errors.New("juego no encontrado")
}

// stubCategories solo implementa la lectura; el resto no se usa aquí.
type stubCategories struct {
	groups      []product.CategoryGroup
	gotInactive bool
	created     product.GroupInput
	saved       *product.CategoryGroup
}

func (s *stubCategories) ListByGame(_ context.Context, _ int64, includeInactive bool) ([]product.CategoryGroup, error) {
	s.gotInactive = includeInactive
	return s.groups, nil
}
func (s *stubCategories) GetGroup(_ context.Context, id int64) (product.CategoryGroup, error) {
	if s.saved != nil && s.saved.ID == id {
		return *s.saved, nil
	}
	return product.CategoryGroup{}, product.ErrCategoryGroupNotFound
}
func (s *stubCategories) CreateGroup(_ context.Context, gameID int64, in product.GroupInput) (product.CategoryGroup, error) {
	s.created = in
	g := product.CategoryGroup{ID: 7, GameID: gameID, Slug: in.Slug, Name: in.Name, Multi: true, Active: true}
	if in.Section != nil {
		g.Section = *in.Section
	}
	s.saved = &g
	return g, nil
}
func (s *stubCategories) UpdateGroup(_ context.Context, g product.CategoryGroup) (product.CategoryGroup, error) {
	s.saved = &g
	return g, nil
}
func (s *stubCategories) DeleteGroup(context.Context, int64) error     { return nil }
func (s *stubCategories) ReorderGroups(context.Context, []int64) error { return nil }
func (s *stubCategories) GetCategory(context.Context, int64) (product.Category, error) {
	return product.Category{}, product.ErrCategoryNotFound
}
func (s *stubCategories) CreateCategory(context.Context, int64, product.CategoryInput) (product.Category, error) {
	return product.Category{}, nil
}
func (s *stubCategories) UpdateCategory(context.Context, product.Category) (product.Category, error) {
	return product.Category{}, nil
}
func (s *stubCategories) DeleteCategory(context.Context, int64) error { return nil }
func (s *stubCategories) ReorderCategories(context.Context, int64, []int64) error {
	return nil
}

func newCategoryTestRouter(repo *stubCategories) http.Handler {
	uc := appProduct.NewCategoriesUseCase(repo, stubGames{
		"mtg":    {ID: 1, Code: "MTG", Name: "Magic", Active: true},
		"oculto": {ID: 2, Code: "oculto", Name: "Oculto", Active: false},
	})
	return NewRouter(Handlers{
		Categories:     NewCategoryHandler(uc),
		AuthMiddleware: NewAuthMiddleware([]byte("test-secret")),
	})
}

func TestPublicGameCategoriesContract(t *testing.T) {
	repo := &stubCategories{groups: []product.CategoryGroup{{
		ID: 1, Slug: "formato", Name: "Formato", Multi: true, Active: true, Section: "Juego",
		Categories: []product.Category{{ID: 3, Slug: "commander", Name: "Commander", Active: true, ProductsCount: 9}},
	}}}
	router := newCategoryTestRouter(repo)

	// "magic" es el alias histórico de mtg.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/games/magic/categories", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if repo.gotInactive {
		t.Error("el público no debe pedir los inactivos")
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["game"] != "mtg" {
		t.Errorf("game = %v", body["game"])
	}
	group := body["groups"].([]any)[0].(map[string]any)
	if _, ok := group["active"]; ok {
		t.Error("el público no debe ver active del grupo")
	}
	cat := group["categories"].([]any)[0].(map[string]any)
	if _, ok := cat["products_count"]; ok {
		t.Error("el público no debe ver products_count")
	}
	if group["section"] != "Juego" {
		t.Errorf("section = %v", group["section"])
	}
	if cat["slug"] != "commander" {
		t.Errorf("categoría %v", cat)
	}

	for _, path := range []string{"/games/oculto/categories", "/games/nada/categories"} {
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, rec.Code)
		}
	}
}

// Las rutas de categorías viven en el router raíz junto al subrouter /admin.
// Sin sesión todas deben llegar a un RequireAuth (401) y no caer en 404/405:
// así se comprueba que ni las nuevas ni las de juegos quedaron tapadas.
func TestAdminCategoryRoutesDoNotShadowAdminRouter(t *testing.T) {
	router := newCategoryTestRouter(&stubCategories{})
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/admin/games"},
		{http.MethodPut, "/admin/games/5"},
		{http.MethodPost, "/admin/games/5/icon"},
		{http.MethodGet, "/admin/games/mtg/categories"},
		{http.MethodPost, "/admin/games/mtg/category-groups"},
		{http.MethodPatch, "/admin/category-groups/reorder"},
		{http.MethodPut, "/admin/category-groups/3"},
		{http.MethodDelete, "/admin/category-groups/3"},
		{http.MethodPost, "/admin/category-groups/3/categories"},
		{http.MethodPatch, "/admin/category-groups/3/categories/reorder"},
		{http.MethodPut, "/admin/categories/4"},
		{http.MethodDelete, "/admin/categories/4"},
		{http.MethodGet, "/admin/products"},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(rt.method, rt.path, strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status %d, want 401", rt.method, rt.path, rec.Code)
		}
	}
}

func TestCreateGroupRejectsReservedSlug(t *testing.T) {
	repo := &stubCategories{}
	h := NewCategoryHandler(appProduct.NewCategoriesUseCase(repo, stubGames{"mtg": {ID: 1, Code: "mtg"}}))

	req := httptest.NewRequest(http.MethodPost, "/admin/games/mtg/category-groups", strings.NewReader(`{"name":"Idioma"}`))
	req.SetPathValue("code", "mtg")
	rec := httptest.NewRecorder()
	h.CreateGroup(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	req = httptest.NewRequest(http.MethodPost, "/admin/games/mtg/category-groups", strings.NewReader(`{"name":"Tipo de producto","multi":false}`))
	req.SetPathValue("code", "mtg")
	rec = httptest.NewRecorder()
	h.CreateGroup(rec, req)
	if rec.Code != http.StatusCreated || repo.created.Slug != "tipo-de-producto" || repo.created.Multi == nil || *repo.created.Multi {
		t.Fatalf("status %d, input %+v", rec.Code, repo.created)
	}
}

// La sección siempre sale en el JSON (también vacía) y editar un grupo sin
// mandarla la conserva; mandarla vacía la quita.
func TestGroupSectionRoundTrip(t *testing.T) {
	repo := &stubCategories{}
	h := NewCategoryHandler(appProduct.NewCategoriesUseCase(repo, stubGames{"pokemon": {ID: 2, Code: "pokemon"}}))

	send := func(handler func(http.ResponseWriter, *http.Request), method, body string, pathValues map[string]string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, "/", strings.NewReader(body))
		for k, v := range pathValues {
			req.SetPathValue(k, v)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code >= 300 {
			t.Fatalf("%s %s: status %d: %s", method, body, rec.Code, rec.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	got := send(h.CreateGroup, http.MethodPost, `{"name":"Delta Reign","section":"  Expansiones "}`, map[string]string{"code": "pokemon"})
	if got["section"] != "Expansiones" {
		t.Fatalf("alta: section = %v", got["section"])
	}
	got = send(h.UpdateGroup, http.MethodPut, `{"name":"Delta Reign 2"}`, map[string]string{"id": "7"})
	if got["section"] != "Expansiones" || got["name"] != "Delta Reign 2" {
		t.Fatalf("edición sin section: %v", got)
	}
	got = send(h.UpdateGroup, http.MethodPut, `{"section":""}`, map[string]string{"id": "7"})
	if section, ok := got["section"]; !ok || section != "" {
		t.Fatalf("section vacía debía salir como \"\": %v", got)
	}

	req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"section":"`+strings.Repeat("x", 61)+`"}`))
	req.SetPathValue("id", "7")
	rec := httptest.NewRecorder()
	h.UpdateGroup(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("sección larga: status %d, want 400", rec.Code)
	}
}
