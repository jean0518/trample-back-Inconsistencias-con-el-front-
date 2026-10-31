package out

import (
	"context"

	"trample-back/internal/domain/product"
)

// CategoryRepository persiste los grupos de categorías de cada juego y sus
// valores. Las asignaciones a productos viven en ProductRepository.
type CategoryRepository interface {
	// ListByGame devuelve los grupos del juego con sus valores, ordenados por
	// posición. includeInactive (panel) incluye los desactivados y rellena
	// ProductsCount.
	ListByGame(ctx context.Context, gameID int64, includeInactive bool) ([]product.CategoryGroup, error)

	GetGroup(ctx context.Context, id int64) (product.CategoryGroup, error)
	// CreateGroup devuelve product.ErrCategorySlugTaken si el slug ya existe en
	// el juego. Position nil = al final.
	CreateGroup(ctx context.Context, gameID int64, in product.GroupInput) (product.CategoryGroup, error)
	// UpdateGroup guarda el grupo ya validado. Si pasa a multi = false y hay
	// productos con varios valores del grupo devuelve ErrCategoryMultiConflict.
	UpdateGroup(ctx context.Context, g product.CategoryGroup) (product.CategoryGroup, error)
	DeleteGroup(ctx context.Context, id int64) error
	// ReorderGroups pone la posición de cada grupo según su índice en ids.
	// Todos deben ser del mismo juego.
	ReorderGroups(ctx context.Context, ids []int64) error

	GetCategory(ctx context.Context, id int64) (product.Category, error)
	CreateCategory(ctx context.Context, groupID int64, in product.CategoryInput) (product.Category, error)
	UpdateCategory(ctx context.Context, c product.Category) (product.Category, error)
	DeleteCategory(ctx context.Context, id int64) error
	// ReorderCategories pone la posición de cada valor según su índice en ids.
	// Todos deben ser del grupo.
	ReorderCategories(ctx context.Context, groupID int64, ids []int64) error
}
