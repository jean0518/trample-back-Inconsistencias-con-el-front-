package postgres

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"trample-back/internal/domain/product"
)

// Asignación y filtro de categorías de los productos. Las categorías son por
// juego (category_groups.game_id), mientras products.game guarda el código del
// juego, así que el cruce se hace por código normalizado.

// normalizedProductGameSQL es el código de juego del producto en la forma de
// games.code en minúsculas, con el alias histórico magic → mtg.
const normalizedProductGameSQL = `CASE WHEN LOWER(TRIM(COALESCE(p.game, ''))) = 'magic' THEN 'mtg'
	ELSE LOWER(TRIM(COALESCE(p.game, ''))) END`

// categoryRefsTx lee lo necesario para validar una asignación.
func categoryRefsTx(ctx context.Context, tx pgx.Tx, ids []int64) ([]product.CategoryRef, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT c.id, c.name, g.id, g.name, g.multi, LOWER(gm.code)
		  FROM categories c
		  JOIN category_groups g ON g.id = c.group_id
		  JOIN games gm ON gm.id = g.game_id
		 WHERE c.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("leer categorías: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (product.CategoryRef, error) {
		var r product.CategoryRef
		err := row.Scan(&r.ID, &r.Name, &r.GroupID, &r.GroupName, &r.GroupMulti, &r.Game)
		return r, err
	})
}

// replaceProductCategoriesTx valida y reemplaza el conjunto completo de
// categorías del producto.
func replaceProductCategoriesTx(ctx context.Context, tx pgx.Tx, productID int64, game string, ids []int64) error {
	ids = product.DedupeIDs(ids)
	refs, err := categoryRefsTx(ctx, tx, ids)
	if err != nil {
		return err
	}
	if err := product.ValidateCategoryAssignment(game, ids, refs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM product_categories WHERE product_id = $1`, productID); err != nil {
		return fmt.Errorf("quitar categorías del producto: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO product_categories (product_id, category_id)
		SELECT $1::bigint, unnest($2::bigint[])`, productID, ids); err != nil {
		return fmt.Errorf("asignar categorías al producto: %w", err)
	}
	return nil
}

// pruneForeignCategoriesTx quita a los productos las categorías que no son de
// su juego actual. Se llama tras cambiar el juego de un producto.
func pruneForeignCategoriesTx(ctx context.Context, tx pgx.Tx, productIDs []int64) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM product_categories pc
		 USING products p, categories c, category_groups g, games gm
		 WHERE pc.product_id = ANY($1)
		   AND p.id = pc.product_id
		   AND c.id = pc.category_id
		   AND g.id = c.group_id
		   AND gm.id = g.game_id
		   AND LOWER(gm.code) <> `+normalizedProductGameSQL, productIDs); err != nil {
		return fmt.Errorf("quitar categorías de otro juego: %w", err)
	}
	return nil
}

// bulkCategoriesTx quita y agrega categorías a varios productos. Una categoría
// que no es del juego de un producto no se le agrega y el producto queda en
// skipped. En un grupo de un solo valor, agregar reemplaza el valor anterior.
// Devuelve cuántos productos existentes no quedaron omitidos.
func bulkCategoriesTx(ctx context.Context, tx pgx.Tx, ids, add, remove []int64) (int, []int64, error) {
	if len(remove) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM product_categories WHERE product_id = ANY($1) AND category_id = ANY($2)`, ids, remove); err != nil {
			return 0, nil, fmt.Errorf("quitar categorías en bloque: %w", err)
		}
	}

	rows, err := tx.Query(ctx, `SELECT p.id, `+normalizedProductGameSQL+` FROM products p WHERE p.id = ANY($1) ORDER BY p.id FOR UPDATE`, ids)
	if err != nil {
		return 0, nil, fmt.Errorf("leer productos: %w", err)
	}
	type productGame struct {
		id   int64
		game string
	}
	products, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (productGame, error) {
		var p productGame
		err := row.Scan(&p.id, &p.game)
		return p, err
	})
	if err != nil {
		return 0, nil, fmt.Errorf("escanear productos: %w", err)
	}

	skipped := []int64{}
	if len(add) == 0 {
		return len(products), skipped, nil
	}
	refs, err := categoryRefsTx(ctx, tx, add)
	if err != nil {
		return 0, nil, err
	}
	byID := make(map[int64]product.CategoryRef, len(refs))
	for _, r := range refs {
		byID[r.ID] = r
	}

	for _, p := range products {
		omitted := false
		for _, catID := range add {
			ref, ok := byID[catID]
			if !ok || p.game == "" || product.NormalizeGameCode(ref.Game) != p.game {
				omitted = true
				continue
			}
			if !ref.GroupMulti {
				if _, err := tx.Exec(ctx, `
					DELETE FROM product_categories pc
					 USING categories c
					 WHERE pc.product_id = $1 AND c.id = pc.category_id
					   AND c.group_id = $2 AND c.id <> $3`, p.id, ref.GroupID, catID); err != nil {
					return 0, nil, fmt.Errorf("reemplazar valor del grupo: %w", err)
				}
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO product_categories (product_id, category_id) VALUES ($1, $2)
				ON CONFLICT DO NOTHING`, p.id, catID); err != nil {
				return 0, nil, fmt.Errorf("agregar categoría en bloque: %w", err)
			}
		}
		if omitted {
			skipped = append(skipped, p.id)
		}
	}
	return len(products) - len(skipped), skipped, nil
}

// categoriesFor trae las categorías de varios productos en una sola consulta,
// ordenadas por grupo y valor. Incluye las desactivadas marcadas con Active =
// false: el handler decide si el público las ve.
func (r *ProductRepositoryPG) categoriesFor(ctx context.Context, ids []int64) (map[int64][]product.ProductCategory, error) {
	out := make(map[int64][]product.ProductCategory, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT pc.product_id, c.id, c.slug, c.name, g.id, g.slug, g.name, c.active AND g.active
		  FROM product_categories pc
		  JOIN categories c ON c.id = pc.category_id
		  JOIN category_groups g ON g.id = c.group_id
		 WHERE pc.product_id = ANY($1)
		 ORDER BY pc.product_id, g.position, g.name, c.position, c.name`, ids)
	if err != nil {
		return nil, fmt.Errorf("leer categorías de productos: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var productID int64
		var c product.ProductCategory
		if err := rows.Scan(&productID, &c.ID, &c.Slug, &c.Name, &c.GroupID, &c.GroupSlug, &c.GroupName, &c.Active); err != nil {
			return nil, fmt.Errorf("escanear categoría de producto: %w", err)
		}
		out[productID] = append(out[productID], c)
	}
	return out, rows.Err()
}

// categoryFilterSets traduce el filtro grupo → slugs a los ids de categoría de
// cada grupo, para el juego dado. Los grupos o valores que no existen (o están
// desactivados, salvo en el panel) se descartan: un enlace viejo no debe dejar
// la página vacía. El resultado sale ordenado para que la consulta sea estable.
func (r *ProductRepositoryPG) categoryFilterSets(ctx context.Context, game string, filter map[string][]string, includeInactive bool) ([][]int64, error) {
	if len(filter) == 0 || game == "" {
		return nil, nil
	}
	groupSlugs := make([]string, 0, len(filter))
	for g := range filter {
		groupSlugs = append(groupSlugs, g)
	}
	sort.Strings(groupSlugs)

	rows, err := r.db.Query(ctx, `
		SELECT g.slug, c.slug, c.id
		  FROM category_groups g
		  JOIN games gm ON gm.id = g.game_id
		  JOIN categories c ON c.group_id = g.id
		 WHERE LOWER(gm.code) = ANY($1) AND g.slug = ANY($2)
		   AND ((g.active AND c.active) OR $3)`,
		productGameFilterValues(game), groupSlugs, includeInactive)
	if err != nil {
		return nil, fmt.Errorf("resolver filtro de categorías: %w", err)
	}
	defer rows.Close()

	byGroup := map[string][]int64{}
	for rows.Next() {
		var groupSlug, slug string
		var id int64
		if err := rows.Scan(&groupSlug, &slug, &id); err != nil {
			return nil, fmt.Errorf("escanear filtro de categorías: %w", err)
		}
		for _, wanted := range filter[groupSlug] {
			if strings.EqualFold(wanted, slug) {
				byGroup[groupSlug] = append(byGroup[groupSlug], id)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sets := make([][]int64, 0, len(byGroup))
	for _, g := range groupSlugs {
		if ids := byGroup[g]; len(ids) > 0 {
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
			sets = append(sets, ids)
		}
	}
	return sets, nil
}
