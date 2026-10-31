package product

import (
	"context"
	"errors"
	"fmt"

	"trample-back/internal/domain/catalog"
	"trample-back/internal/domain/product"
	"trample-back/internal/ports/out"
)

// ErrGameNotFound indica que el código de juego de la ruta no existe.
var ErrGameNotFound = errors.New("juego no encontrado")

// maxReorderIDs acota el cuerpo de los endpoints de orden.
const maxReorderIDs = 500

// CategoriesUseCase lee y administra las categorías personalizadas de cada
// juego. La lectura pública solo ve lo activo; el panel ve todo con el número
// de productos de cada valor.
type CategoriesUseCase struct {
	repo  out.CategoryRepository
	games GameLookup
}

// NewCategoriesUseCase construye el caso de uso.
func NewCategoriesUseCase(repo out.CategoryRepository, games GameLookup) *CategoriesUseCase {
	return &CategoriesUseCase{repo: repo, games: games}
}

func (uc *CategoriesUseCase) game(ctx context.Context, code string) (catalog.Game, error) {
	code = product.NormalizeGameCode(code)
	if code == "" || !product.ValidGame(code) {
		return catalog.Game{}, ErrGameNotFound
	}
	g, err := uc.games.GetByCode(ctx, code)
	if err != nil {
		return catalog.Game{}, ErrGameNotFound
	}
	return g, nil
}

// ListByGame devuelve el código normalizado del juego y sus grupos. Para el
// público un juego desactivado no existe.
func (uc *CategoriesUseCase) ListByGame(ctx context.Context, gameCode string, admin bool) (string, []product.CategoryGroup, error) {
	g, err := uc.game(ctx, gameCode)
	if err != nil {
		return "", nil, err
	}
	if !admin && !g.Active {
		return "", nil, ErrGameNotFound
	}
	groups, err := uc.repo.ListByGame(ctx, g.ID, admin)
	if err != nil {
		return "", nil, err
	}
	return product.NormalizeGameCode(g.Code), groups, nil
}

// CreateGroup crea un grupo en el juego.
func (uc *CategoriesUseCase) CreateGroup(ctx context.Context, gameCode string, in product.GroupInput) (product.CategoryGroup, error) {
	g, err := uc.game(ctx, gameCode)
	if err != nil {
		return product.CategoryGroup{}, err
	}
	valid, err := in.ValidateNew()
	if err != nil {
		return product.CategoryGroup{}, err
	}
	return uc.repo.CreateGroup(ctx, g.ID, valid)
}

// UpdateGroup edita un grupo; los campos omitidos se conservan.
func (uc *CategoriesUseCase) UpdateGroup(ctx context.Context, id int64, in product.GroupInput) (product.CategoryGroup, error) {
	current, err := uc.repo.GetGroup(ctx, id)
	if err != nil {
		return product.CategoryGroup{}, err
	}
	next, err := in.ApplyTo(current)
	if err != nil {
		return product.CategoryGroup{}, err
	}
	return uc.repo.UpdateGroup(ctx, next)
}

// DeleteGroup borra el grupo, sus valores y sus asignaciones.
func (uc *CategoriesUseCase) DeleteGroup(ctx context.Context, id int64) error {
	return uc.repo.DeleteGroup(ctx, id)
}

// ReorderGroups ordena los grupos de un juego.
func (uc *CategoriesUseCase) ReorderGroups(ctx context.Context, ids []int64) error {
	ids, err := reorderIDs(ids)
	if err != nil {
		return err
	}
	return uc.repo.ReorderGroups(ctx, ids)
}

// CreateCategory crea un valor en el grupo.
func (uc *CategoriesUseCase) CreateCategory(ctx context.Context, groupID int64, in product.CategoryInput) (product.Category, error) {
	valid, err := in.ValidateNew()
	if err != nil {
		return product.Category{}, err
	}
	return uc.repo.CreateCategory(ctx, groupID, valid)
}

// UpdateCategory edita un valor; los campos omitidos se conservan.
func (uc *CategoriesUseCase) UpdateCategory(ctx context.Context, id int64, in product.CategoryInput) (product.Category, error) {
	current, err := uc.repo.GetCategory(ctx, id)
	if err != nil {
		return product.Category{}, err
	}
	next, err := in.ApplyTo(current)
	if err != nil {
		return product.Category{}, err
	}
	return uc.repo.UpdateCategory(ctx, next)
}

// DeleteCategory borra el valor y sus asignaciones.
func (uc *CategoriesUseCase) DeleteCategory(ctx context.Context, id int64) error {
	return uc.repo.DeleteCategory(ctx, id)
}

// ReorderCategories ordena los valores de un grupo.
func (uc *CategoriesUseCase) ReorderCategories(ctx context.Context, groupID int64, ids []int64) error {
	ids, err := reorderIDs(ids)
	if err != nil {
		return err
	}
	return uc.repo.ReorderCategories(ctx, groupID, ids)
}

func reorderIDs(ids []int64) ([]int64, error) {
	ids = product.DedupeIDs(ids)
	if len(ids) == 0 {
		return nil, errors.New("el orden requiere al menos un id")
	}
	if len(ids) > maxReorderIDs {
		return nil, fmt.Errorf("el orden admite máximo %d ids", maxReorderIDs)
	}
	return ids, nil
}
