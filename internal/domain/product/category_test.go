package product

import (
	"reflect"
	"strings"
	"testing"
)

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"Reality Fracture":        "reality-fracture",
		"  Tipo de producto  ":    "tipo-de-producto",
		"Expansión":               "expansion",
		"Inglés / Español!!":      "ingles-espanol",
		"---":                     "",
		"Commander 2025":          "commander-2025",
		strings.Repeat("a", 60):   strings.Repeat("a", MaxSlugLength),
		strings.Repeat("ab ", 30): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGroupInputValidateNew(t *testing.T) {
	g, err := GroupInput{Name: " Formato "}.ValidateNew()
	if err != nil || g.Name != "Formato" || g.Slug != "formato" {
		t.Fatalf("got %+v %v", g, err)
	}
	// "Orden" genera el slug "orden", que es una clave fija de la URL.
	if _, err := (GroupInput{Name: "Orden"}).ValidateNew(); err == nil {
		t.Fatal("el slug autogenerado reservado debía fallar")
	}
}

func TestGroupInputRejectsReservedAndBadSlugs(t *testing.T) {
	for _, in := range []GroupInput{
		{Name: "Juego"},                  // slug "juego" reservado
		{Name: "Algo", Slug: "pagina"},   // reservado explícito
		{Name: "Algo", Slug: "Mal Slug"}, // espacios
		{Name: "Algo", Slug: "-x"},       // empieza con guion
		{Name: "   "},                    // sin nombre
		{Name: "¡¡!!"},                   // slug vacío
	} {
		if _, err := in.ValidateNew(); err == nil {
			t.Errorf("%+v debía fallar", in)
		}
	}
}

func TestGroupInputApplyToKeepsOmittedFields(t *testing.T) {
	current := CategoryGroup{ID: 1, Slug: "formato", Name: "Formato", Multi: true, Position: 2, Active: true}
	off := false
	got, err := GroupInput{Multi: &off}.ApplyTo(current)
	if err != nil {
		t.Fatal(err)
	}
	want := current
	want.Multi = false
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if _, err := (GroupInput{Slug: "q"}).ApplyTo(current); err == nil {
		t.Error("slug reservado en la edición debía fallar")
	}
}

func TestValidateCategoryAssignment(t *testing.T) {
	refs := []CategoryRef{
		{ID: 1, Name: "Commander", GroupID: 10, GroupName: "Formato", GroupMulti: true, Game: "mtg"},
		{ID: 2, Name: "Standard", GroupID: 10, GroupName: "Formato", GroupMulti: true, Game: "mtg"},
		{ID: 3, Name: "Reality Fracture", GroupID: 20, GroupName: "Expansión", GroupMulti: false, Game: "mtg"},
		{ID: 4, Name: "Otra", GroupID: 20, GroupName: "Expansión", GroupMulti: false, Game: "mtg"},
		{ID: 5, Name: "Escarlata", GroupID: 30, GroupName: "Expansión", GroupMulti: false, Game: "pokemon"},
	}
	if err := ValidateCategoryAssignment("mtg", []int64{1, 2, 3}, refs); err != nil {
		t.Errorf("asignación válida falló: %v", err)
	}
	// El alias histórico magic cuenta como mtg.
	if err := ValidateCategoryAssignment("magic", []int64{1}, refs); err != nil {
		t.Errorf("alias magic falló: %v", err)
	}
	for name, tc := range map[string]struct {
		game string
		ids  []int64
	}{
		"inexistente":        {"mtg", []int64{99}},
		"otro juego":         {"mtg", []int64{5}},
		"dos en grupo único": {"mtg", []int64{3, 4}},
		"sin juego":          {"", []int64{1}},
	} {
		if err := ValidateCategoryAssignment(tc.game, tc.ids, refs); err == nil {
			t.Errorf("%s: debía fallar", name)
		} else if !strings.HasPrefix(err.Error(), "la categoría") {
			t.Errorf("%s: el error %q no empieza por 'la categoría' (el handler no lo verá como 400)", name, err)
		}
	}
}

func TestParseCategoryFilter(t *testing.T) {
	got := ParseCategoryFilter([]string{
		"formato:standard,commander",
		"formato:commander,vintage",
		"Expansion: Reality-Fracture ",
		"sin-dos-puntos",
		":commander",
		"tipo:",
		"tipo:mal slug,,",
	})
	want := map[string][]string{
		"formato":   {"commander", "standard", "vintage"},
		"expansion": {"reality-fracture"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestInputValidateDedupesCategoriesAndRequiresGame(t *testing.T) {
	ids := []int64{3, 1, 3}
	in, err := Input{Title: "Caja", PriceCOP: 1, Game: "mtg", CategoryIDs: &ids}.Validate()
	if err != nil || !reflect.DeepEqual(*in.CategoryIDs, []int64{3, 1}) {
		t.Fatalf("got %v %v", in.CategoryIDs, err)
	}
	if _, err := (Input{Title: "Caja", PriceCOP: 1, CategoryIDs: &ids}).Validate(); err == nil {
		t.Error("categorías sin juego debía fallar")
	}
	empty := []int64{}
	if _, err := (Input{Title: "Caja", PriceCOP: 1, CategoryIDs: &empty}).Validate(); err != nil {
		t.Errorf("lista vacía sin juego es válida (quita todas): %v", err)
	}
}

func TestGroupSection(t *testing.T) {
	long := strings.Repeat("x", MaxCategorySectionLength+1)
	if _, err := (GroupInput{Name: "Delta Reign", Section: &long}).ValidateNew(); err == nil {
		t.Error("sección de 61 caracteres debía fallar")
	}
	padded := "  Expansiones  "
	g, err := GroupInput{Name: "Delta Reign", Section: &padded}.ValidateNew()
	if err != nil || g.Section == nil || *g.Section != "Expansiones" {
		t.Fatalf("alta con espacios: %v %v", g.Section, err)
	}
	if g, _ := (GroupInput{Name: "Delta Reign"}).ValidateNew(); g.Section != nil {
		t.Error("sin sección debe quedar nil")
	}

	current := CategoryGroup{Name: "Delta Reign", Slug: "delta-reign", Section: "Expansiones"}
	kept, err := GroupInput{Name: "Otro"}.ApplyTo(current)
	if err != nil || kept.Section != "Expansiones" {
		t.Fatalf("nil debía conservar la sección: %q %v", kept.Section, err)
	}
	empty := ""
	cleared, err := GroupInput{Section: &empty}.ApplyTo(current)
	if err != nil || cleared.Section != "" {
		t.Fatalf("\"\" debía quitar la sección: %q %v", cleared.Section, err)
	}
	if _, err := (GroupInput{Section: &long}).ApplyTo(current); err == nil {
		t.Error("sección larga en la edición debía fallar")
	}
}
