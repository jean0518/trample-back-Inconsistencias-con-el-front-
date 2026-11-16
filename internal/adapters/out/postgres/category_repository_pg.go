package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"trample-back/internal/domain/product"
)

// CategoryRepositoryPG persiste los grupos de categorías por juego y sus
// valores. Borrar un grupo o un valor limpia sus asignaciones por ON DELETE
// CASCADE.
type CategoryRepositoryPG struct {
	db *pgxpool.Pool
}

// NewCategoryRepositoryPG construye el repositorio.
func NewCategoryRepositoryPG(db *pgxpool.Pool) *CategoryRepositoryPG {
	return &CategoryRepositoryPG{db: db}
}

// slugTaken traduce la violación de los UNIQUE (game_id, slug) y
// (group_id, slug) al error de dominio.
func slugTaken(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return product.ErrCategorySlugTaken
	}
	return err
}

const groupColumns = `id, game_id, slug, name, multi, position, active, section`

func scanGroup(row pgx.Row) (product.CategoryGroup, error) {
	var g product.CategoryGroup
	err := row.Scan(&g.ID, &g.GameID, &g.Slug, &g.Name, &g.Multi, &g.Position, &g.Active, &g.Section)
	return g, err
}

const categoryColumns = `id, group_id, slug, name, position, active`

func scanCategory(row pgx.Row) (product.Category, error) {
	var c product.Category
	err := row.Scan(&c.ID, &c.GroupID, &c.Slug, &c.Name, &c.Position, &c.Active)
	return c, err
}

// ListByGame trae grupos y valores en dos consultas y los arma en memoria.
func (r *CategoryRepositoryPG) ListByGame(ctx context.Context, gameID int64, includeInactive bool) ([]product.CategoryGroup, error) {
	rows, err := r.db.Query(ctx, `
		SELECT `+groupColumns+` FROM category_groups
		 WHERE game_id = $1 AND (active OR $2)
		 ORDER BY position, name, id`, gameID, includeInactive)
	if err != nil {
		return nil, fmt.Errorf("listar grupos de categorías: %w", err)
	}
	groups, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (product.CategoryGroup, error) {
		return scanGroup(row)
	})
	if err != nil {
		return nil, fmt.Errorf("escanear grupo de categorías: %w", err)
	}
	if len(groups) == 0 {
		return []product.CategoryGroup{}, nil
	}

	index := make(map[int64]int, len(groups))
	ids := make([]int64, len(groups))
	for i, g := range groups {
		groups[i].Categories = []product.Category{}
		index[g.ID] = i
		ids[i] = g.ID
	}

	rows, err = r.db.Query(ctx, `
		SELECT c.id, c.group_id, c.slug, c.name, c.position, c.active,
		       CASE WHEN $2 THEN (SELECT count(*) FROM product_categories pc WHERE pc.category_id = c.id) ELSE 0 END::int
		  FROM categories c
		 WHERE c.group_id = ANY($1) AND (c.active OR $2)
		 ORDER BY c.position, c.name, c.id`, ids, includeInactive)
	if err != nil {
		return nil, fmt.Errorf("listar categorías: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c product.Category
		if err := rows.Scan(&c.ID, &c.GroupID, &c.Slug, &c.Name, &c.Position, &c.Active, &c.ProductsCount); err != nil {
			return nil, fmt.Errorf("escanear categoría: %w", err)
		}
		i := index[c.GroupID]
		groups[i].Categories = append(groups[i].Categories, c)
	}
	return groups, rows.Err()
}

// GetGroup devuelve el grupo sin sus valores.
func (r *CategoryRepositoryPG) GetGroup(ctx context.Context, id int64) (product.CategoryGroup, error) {
	g, err := scanGroup(r.db.QueryRow(ctx, `SELECT `+groupColumns+` FROM category_groups WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return g, product.ErrCategoryGroupNotFound
	}
	if err != nil {
		return g, fmt.Errorf("leer grupo de categorías: %w", err)
	}
	return g, nil
}

// CreateGroup inserta el grupo; sin posición lo deja al final del juego.
func (r *CategoryRepositoryPG) CreateGroup(ctx context.Context, gameID int64, in product.GroupInput) (product.CategoryGroup, error) {
	multi, active := true, true
	if in.Multi != nil {
		multi = *in.Multi
	}
	if in.Active != nil {
		active = *in.Active
	}
	section := ""
	if in.Section != nil {
		section = *in.Section
	}
	g, err := scanGroup(r.db.QueryRow(ctx, `
		INSERT INTO category_groups (game_id, slug, name, multi, position, active, section)
		VALUES ($1, $2, $3, $4,
		        COALESCE($5, (SELECT COALESCE(max(position) + 1, 0) FROM category_groups WHERE game_id = $1)),
		        $6, $7)
		RETURNING `+groupColumns,
		gameID, in.Slug, in.Name, multi, in.Position, active, section))
	if err != nil {
		return g, fmt.Errorf("crear grupo de categorías: %w", slugTaken(err))
	}
	g.Categories = []product.Category{}
	return g, nil
}

// UpdateGroup guarda el grupo. Pasar a un solo valor se comprueba dentro de la
// transacción para que una asignación concurrente no deje un producto con dos.
func (r *CategoryRepositoryPG) UpdateGroup(ctx context.Context, g product.CategoryGroup) (product.CategoryGroup, error) {
	var out product.CategoryGroup
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var wasMulti bool
		if err := tx.QueryRow(ctx, `SELECT multi FROM category_groups WHERE id = $1 FOR UPDATE`, g.ID).Scan(&wasMulti); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return product.ErrCategoryGroupNotFound
			}
			return fmt.Errorf("bloquear grupo de categorías: %w", err)
		}
		if wasMulti && !g.Multi {
			var conflict bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
				  SELECT 1 FROM product_categories pc
				    JOIN categories c ON c.id = pc.category_id
				   WHERE c.group_id = $1
				   GROUP BY pc.product_id
				  HAVING count(*) > 1)`, g.ID).Scan(&conflict); err != nil {
				return fmt.Errorf("revisar valores del grupo: %w", err)
			}
			if conflict {
				return product.ErrCategoryMultiConflict
			}
		}
		var err error
		out, err = scanGroup(tx.QueryRow(ctx, `
			UPDATE category_groups
			   SET slug = $2, name = $3, multi = $4, position = $5, active = $6, section = $7, updated_at = now()
			 WHERE id = $1
			RETURNING `+groupColumns,
			g.ID, g.Slug, g.Name, g.Multi, g.Position, g.Active, g.Section))
		if err != nil {
			return fmt.Errorf("actualizar grupo de categorías: %w", slugTaken(err))
		}
		return nil
	})
	if err != nil {
		return product.CategoryGroup{}, err
	}
	out.Categories = []product.Category{}
	return out, nil
}

// DeleteGroup borra el grupo, sus valores y las asignaciones.
func (r *CategoryRepositoryPG) DeleteGroup(ctx context.Context, id int64) error {
	tag, err := r.db.Exec(ctx, `DELETE FROM category_groups WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("borrar grupo de categorías: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return product.ErrCategoryGroupNotFound
	}
	return nil
}

// ReorderGroups numera los grupos según el orden recibido.
func (r *CategoryRepositoryPG) ReorderGroups(ctx context.Context, ids []int64) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var found, games int
		if err := tx.QueryRow(ctx, `
			SELECT count(*), count(DISTINCT game_id) FROM category_groups WHERE id = ANY($1)`, ids).Scan(&found, &games); err != nil {
			return fmt.Errorf("revisar grupos a ordenar: %w", err)
		}
		if found != len(ids) {
			return product.ErrCategoryGroupNotFound
		}
		if games > 1 {
			return errors.New("el orden solo admite grupos de un mismo juego")
		}
		if _, err := tx.Exec(ctx, `
			UPDATE category_groups g SET position = o.ord - 1, updated_at = now()
			  FROM unnest($1::bigint[]) WITH ORDINALITY AS o(id, ord)
			 WHERE g.id = o.id`, ids); err != nil {
			return fmt.Errorf("ordenar grupos de categorías: %w", err)
		}
		return nil
	})
}

// GetCategory devuelve un valor.
func (r *CategoryRepositoryPG) GetCategory(ctx context.Context, id int64) (product.Category, error) {
	c, err := scanCategory(r.db.QueryRow(ctx, `SELECT `+categoryColumns+` FROM categories WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, product.ErrCategoryNotFound
	}
	if err != nil {
		return c, fmt.Errorf("leer categoría: %w", err)
	}
	return c, nil
}

// CreateCategory inserta el valor; sin posición lo deja al final del grupo.
func (r *CategoryRepositoryPG) CreateCategory(ctx context.Context, groupID int64, in product.CategoryInput) (product.Category, error) {
	active := true
	if in.Active != nil {
		active = *in.Active
	}
	c, err := scanCategory(r.db.QueryRow(ctx, `
		INSERT INTO categories (group_id, slug, name, position, active)
		VALUES ($1, $2, $3,
		        COALESCE($4, (SELECT COALESCE(max(position) + 1, 0) FROM categories WHERE group_id = $1)),
		        $5)
		RETURNING `+categoryColumns,
		groupID, in.Slug, in.Name, in.Position, active))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return c, product.ErrCategoryGroupNotFound
		}
		return c, fmt.Errorf("crear categoría: %w", slugTaken(err))
	}
	return c, nil
}

// UpdateCategory guarda el valor y devuelve su número de productos.
func (r *CategoryRepositoryPG) UpdateCategory(ctx context.Context, c product.Category) (product.Category, error) {
	out, err := scanCategory(r.db.QueryRow(ctx, `
		UPDATE categories
		   SET slug = $2, name = $3, position = $4, active = $5, updated_at = now()
		 WHERE id = $1
		RETURNING `+categoryColumns,
		c.ID, c.Slug, c.Name, c.Position, c.Active))
	if errors.Is(err, pgx.ErrNoRows) {
		return out, product.ErrCategoryNotFound
	}
	if err != nil {
		return out, fmt.Errorf("actualizar categoría: %w", slugTaken(err))
	}
	if err := r.db.QueryRow(ctx, `SELECT count(*) FROM product_categories WHERE category_id = $1`, c.ID).Scan(&out.ProductsCount); err != nil {
		return out, fmt.Errorf("contar productos de la categoría: %w", err)
	}
	return out, nil
}

// DeleteCategory borra el valor y sus asignaciones.
func (r *CategoryRepositoryPG) DeleteCategory(ctx context.Context, id int64) error {
	tag, err := r.db.Exec(ctx, `DELETE FROM categories WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("borrar categoría: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return product.ErrCategoryNotFound
	}
	return nil
}

// ReorderCategories numera los valores del grupo según el orden recibido.
func (r *CategoryRepositoryPG) ReorderCategories(ctx context.Context, groupID int64, ids []int64) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var found int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM categories WHERE id = ANY($1) AND group_id = $2`, ids, groupID).Scan(&found); err != nil {
			return fmt.Errorf("revisar categorías a ordenar: %w", err)
		}
		if found != len(ids) {
			return product.ErrCategoryNotFound
		}
		if _, err := tx.Exec(ctx, `
			UPDATE categories c SET position = o.ord - 1, updated_at = now()
			  FROM unnest($1::bigint[]) WITH ORDINALITY AS o(id, ord)
			 WHERE c.id = o.id`, ids); err != nil {
			return fmt.Errorf("ordenar categorías: %w", err)
		}
		return nil
	})
}
