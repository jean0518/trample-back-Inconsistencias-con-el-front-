package http

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	appProduct "trample-back/internal/application/product"
	"trample-back/internal/domain/catalog"
	"trample-back/internal/domain/product"
)

// ProductHandler expone los productos propios de la tienda: lectura pública y
// administración exclusiva del rol admin.
type ProductHandler struct {
	manage *appProduct.ManageUseCase
	query  *appProduct.QueryUseCase
}

// NewProductHandler construye el handler.
func NewProductHandler(manage *appProduct.ManageUseCase, query *appProduct.QueryUseCase) *ProductHandler {
	return &ProductHandler{manage: manage, query: query}
}

type productImageResponse struct {
	ID       int64  `json:"id"`
	Position int    `json:"position"`
	URL      string `json:"url"`
}

type productCategoryGroupRef struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type productCategoryResponse struct {
	ID    int64                   `json:"id"`
	Slug  string                  `json:"slug"`
	Name  string                  `json:"name"`
	Group productCategoryGroupRef `json:"group"`
}

type productResponse struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	PriceCOP    int64  `json:"price_cop"`
	// Stock y Reserved son solo para el panel admin: el público ve available y
	// sold_out, no cuántas unidades hay ni cuántas tienen otros en su carrito.
	Stock     *int   `json:"stock,omitempty"`
	Reserved  *int   `json:"reserved,omitempty"`
	Available int    `json:"available"`
	SoldOut   bool   `json:"sold_out"`
	Status    string `json:"status"`
	Language  string `json:"language,omitempty"`
	Game      string `json:"game,omitempty"`
	// Tipo de producto y datos de preventa. En venta general las fechas y el
	// límite van vacíos.
	SaleType             string                 `json:"sale_type"`
	PresaleStartAt       *time.Time             `json:"presale_start_at,omitempty"`
	UserLimit            *int                   `json:"user_limit,omitempty"`
	AllowsPartialPayment bool                   `json:"allows_partial_payment"`
	AllowsStoreCredit    bool                   `json:"allows_store_credit"`
	PresaleConvertedAt   *time.Time             `json:"presale_converted_at,omitempty"`
	Images               []productImageResponse `json:"images"`
	// Categories va ordenado por grupo y valor. El público no ve las de un
	// grupo o valor desactivado.
	Categories []productCategoryResponse `json:"categories"`
	CreatedAt  time.Time                 `json:"created_at"`
	UpdatedAt  time.Time                 `json:"updated_at"`
}

func toProductResponse(p product.Product, admin bool) productResponse {
	imgs := make([]productImageResponse, 0, len(p.Images))
	for _, i := range p.Images {
		imgs = append(imgs, productImageResponse{ID: i.ID, Position: i.Position, URL: i.URL})
	}
	cats := make([]productCategoryResponse, 0, len(p.Categories))
	for _, c := range p.Categories {
		if !admin && !c.Active {
			continue
		}
		cats = append(cats, productCategoryResponse{
			ID: c.ID, Slug: c.Slug, Name: c.Name,
			Group: productCategoryGroupRef{ID: c.GroupID, Slug: c.GroupSlug, Name: c.GroupName},
		})
	}
	resp := productResponse{
		ID: p.ID, Title: p.Title, Description: p.Description, PriceCOP: p.PriceCOP,
		Available: p.Available(), SoldOut: p.SoldOut(),
		Status: p.Status, Language: p.Language, Game: p.Game,
		SaleType: p.SaleType, PresaleStartAt: p.PresaleStartAt, UserLimit: p.UserLimit,
		AllowsPartialPayment: p.AllowsPartialPayment, AllowsStoreCredit: p.AllowsStoreCredit, PresaleConvertedAt: p.PresaleConvertedAt,
		Images: imgs, Categories: cats,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
	if admin {
		resp.Stock, resp.Reserved = &p.Stock, &p.Reserved
	}
	return resp
}

type productListResponse struct {
	Items  []productResponse `json:"items"`
	Total  int               `json:"total"`
	Limit  int               `json:"limit"`
	Offset int               `json:"offset"`
}

// writeProductError traduce los errores del dominio. Los de validación ya son
// texto pensado para el admin y se muestran tal cual; lo demás es un 500 que
// no filtra detalles.
func writeProductError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, product.ErrNotFound), errors.Is(err, product.ErrImageNotFound):
		Error(w, http.StatusNotFound, err.Error())
	case errors.Is(err, product.ErrHasSales), errors.Is(err, product.ErrUserLimitExceeded):
		Error(w, http.StatusConflict, err.Error())
	case errors.Is(err, product.ErrTooManyImages):
		Error(w, http.StatusUnprocessableEntity, err.Error())
	case isProductValidation(err):
		Error(w, http.StatusBadRequest, err.Error())
	default:
		internalError(w, err)
	}
}

// isProductValidation reconoce los errores de entrada. El dominio los devuelve
// como errores simples (sin tipo propio), así que se distinguen de los internos
// porque ningún error de base de datos contiene estos prefijos.
func isProductValidation(err error) bool {
	msg := err.Error()
	for _, prefix := range []string{
		"el título", "la descripción", "el precio", "el stock", "el juego", "el código de juego", "estado inválido", "selecciona",
		"la URL de la imagen", "la imagen", "el archivo", "formato no soportado", "la categoría", "category_ids",
		"no se pudo identificar",
	} {
		if strings.HasPrefix(msg, prefix) {
			return true
		}
	}
	return false
}

func parseProductID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func listFilterFromQuery(r *http.Request) product.ListFilter {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	minPrice, _ := strconv.ParseInt(q.Get("min_price"), 10, 64)
	maxPrice, _ := strconv.ParseInt(q.Get("max_price"), 10, 64)
	var soldOut *bool
	if raw := q.Get("sold_out"); raw == "true" || raw == "false" {
		v := raw == "true"
		soldOut = &v
	}
	sort := q.Get("sort")
	switch sort {
	case "relevance", "price-asc", "price-desc", "name", "newest":
	default:
		sort = ""
	}
	return product.ListFilter{
		// cat=grupo:valor1,valor2 (repetible). El repositorio lo ignora sin game.
		Categories: product.ParseCategoryFilter(q["cat"]),
		Query:      q.Get("q"),
		Game:       strings.ToLower(strings.TrimSpace(q.Get("game"))),
		Status:     q.Get("status"),
		Language:   q.Get("language"),
		SaleType:   q.Get("sale_type"),
		MinPrice:   minPrice,
		MaxPrice:   maxPrice,
		SoldOut:    soldOut,
		Sort:       sort,
		Limit:      limit,
		Offset:     offset,
	}
}

func (h *ProductHandler) list(w http.ResponseWriter, r *http.Request, admin bool) {
	f := listFilterFromQuery(r)
	f.IncludeHidden = admin
	items, total, err := h.query.List(r.Context(), f, admin)
	if err != nil {
		internalError(w, err)
		return
	}
	f = f.Normalize()
	resp := productListResponse{Items: make([]productResponse, 0, len(items)), Total: total, Limit: f.Limit, Offset: f.Offset}
	for _, p := range items {
		resp.Items = append(resp.Items, toProductResponse(p, admin))
	}
	JSON(w, http.StatusOK, resp)
}

// List devuelve los productos publicados de la tienda.
//
//	@Summary  Listar productos publicados
//	@Tags     products
//	@Router   /products [get]
func (h *ProductHandler) List(w http.ResponseWriter, r *http.Request) { h.list(w, r, false) }

// ListAdmin devuelve todos los productos, incluidos los ocultos.
//
//	@Summary  Listar todos los productos (admin)
//	@Tags     products
//	@Router   /admin/products [get]
func (h *ProductHandler) ListAdmin(w http.ResponseWriter, r *http.Request) { h.list(w, r, true) }

func (h *ProductHandler) get(w http.ResponseWriter, r *http.Request, admin bool) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de producto inválido")
		return
	}
	p, err := h.query.Get(r.Context(), id, admin)
	if err != nil {
		writeProductError(w, err)
		return
	}
	JSON(w, http.StatusOK, toProductResponse(p, admin))
}

// Get devuelve un producto publicado.
//
//	@Router /products/{id} [get]
func (h *ProductHandler) Get(w http.ResponseWriter, r *http.Request) { h.get(w, r, false) }

// GetAdmin devuelve un producto aunque esté oculto.
//
//	@Router /admin/products/{id} [get]
func (h *ProductHandler) GetAdmin(w http.ResponseWriter, r *http.Request) { h.get(w, r, true) }

type productBody struct {
	Title                string     `json:"title"`
	Description          string     `json:"description"`
	PriceCOP             int64      `json:"price_cop"`
	Stock                int        `json:"stock"`
	Status               string     `json:"status"`
	Language             string     `json:"language"`
	Game                 string     `json:"game"`
	SaleType             string     `json:"sale_type"`
	PresaleStartAt       *time.Time `json:"presale_start_at"`
	UserLimit            *int       `json:"user_limit"`
	AllowsPartialPayment bool       `json:"allows_partial_payment"`
	AllowsStoreCredit    bool       `json:"allows_store_credit"`
	ImageURLs            []string   `json:"image_urls"`
	// CategoryIDs reemplaza las categorías del producto. Omitido (null) = no
	// se tocan; [] = quitarlas todas.
	CategoryIDs *[]int64 `json:"category_ids"`
}

// Create da de alta un producto.
//
// Acepta JSON (fotos por URL en image_urls) o multipart/form-data (archivos en
// el campo repetido "images" y/o URLs en "image_urls"). Si el producto se
// guarda pero una foto falla responde 422 con el producto ya creado, porque
// reenviar el formulario lo duplicaría.
//
//	@Router /admin/products [post]
func (h *ProductHandler) Create(w http.ResponseWriter, r *http.Request) {
	body, uploads, err := decodeProductForm(w, r)
	if err != nil {
		Error(w, http.StatusBadRequest, err.Error())
		return
	}
	user, ok := AuthFromContext(r.Context())
	if !ok {
		Error(w, http.StatusUnauthorized, "no autenticado")
		return
	}

	p, err := h.manage.Create(r.Context(), user.ID, appProduct.CreateInput{
		Title: body.Title, Description: body.Description, PriceCOP: body.PriceCOP,
		Stock: body.Stock, Status: body.Status, Language: body.Language, Game: body.Game,
		SaleType: body.SaleType, PresaleStartAt: body.PresaleStartAt, UserLimit: body.UserLimit,
		AllowsPartialPayment: body.AllowsPartialPayment,
		AllowsStoreCredit:    body.AllowsStoreCredit,
		CategoryIDs:          body.CategoryIDs, ImageURLs: body.ImageURLs, Uploads: uploads,
	})
	if errors.Is(err, product.ErrImageAttachment) {
		JSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":   err.Error(),
			"product": toProductResponse(p, true),
		})
		return
	}
	if err != nil {
		writeProductError(w, err)
		return
	}
	JSON(w, http.StatusCreated, toProductResponse(p, true))
}

// Update reemplaza los datos editables y, si llega category_ids, las
// categorías.
//
//	@Router /admin/products/{id} [put]
func (h *ProductHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de producto inválido")
		return
	}
	var body productBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	p, err := h.manage.Update(r.Context(), id, product.Input{
		Title: body.Title, Description: body.Description, PriceCOP: body.PriceCOP, Stock: body.Stock, Language: body.Language, Game: body.Game,
		SaleType: body.SaleType, PresaleStartAt: body.PresaleStartAt, UserLimit: body.UserLimit,
		AllowsPartialPayment: body.AllowsPartialPayment,
		AllowsStoreCredit:    body.AllowsStoreCredit,
		CategoryIDs:          body.CategoryIDs,
	})
	if err != nil {
		writeProductError(w, err)
		return
	}
	JSON(w, http.StatusOK, toProductResponse(p, true))
}

// SetStatus oculta o publica el producto.
//
//	@Router /admin/products/{id}/status [patch]
func (h *ProductHandler) SetStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de producto inválido")
		return
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	p, err := h.manage.SetStatus(r.Context(), id, body.Status)
	if err != nil {
		writeProductError(w, err)
		return
	}
	JSON(w, http.StatusOK, toProductResponse(p, true))
}

type bulkProductBody struct {
	IDs               []int64 `json:"ids"`
	Status            *string `json:"status"`
	Game              *string `json:"game"`
	AddCategoryIDs    []int64 `json:"add_category_ids"`
	RemoveCategoryIDs []int64 `json:"remove_category_ids"`
}

// BulkUpdate oculta, publica, cambia el juego o agrega/quita categorías de
// varios productos a la vez. Los campos omitidos no se modifican; game vacío
// quita la clasificación. skipped lista los productos que no recibieron alguna
// categoría por ser de otro juego.
//
//	@Router /admin/products/bulk [patch]
func (h *ProductHandler) BulkUpdate(w http.ResponseWriter, r *http.Request) {
	var body bulkProductBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	res, err := h.manage.BulkUpdate(r.Context(), product.BulkUpdate{
		IDs: body.IDs, Status: body.Status, Game: body.Game,
		AddCategoryIDs: body.AddCategoryIDs, RemoveCategoryIDs: body.RemoveCategoryIDs,
	})
	if err != nil {
		writeProductError(w, err)
		return
	}
	skipped := res.Skipped
	if skipped == nil {
		skipped = []int64{}
	}
	JSON(w, http.StatusOK, map[string]any{"updated": res.Updated, "skipped": skipped})
}

type convertPresalesBody struct {
	IDs []int64 `json:"ids"`
}

// ConvertPresales pasa a venta general las preventas marcadas.
//
//	@Router /admin/products/presales/convert [post]
func (h *ProductHandler) ConvertPresales(w http.ResponseWriter, r *http.Request) {
	var body convertPresalesBody
	if err := Decode(r, &body); err != nil {
		Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
		return
	}
	updated, err := h.manage.ConvertPresales(r.Context(), body.IDs)
	if err != nil {
		writeProductError(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]int{"updated": updated})
}

// Delete borra un producto sin ventas.
//
//	@Router /admin/products/{id} [delete]
func (h *ProductHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de producto inválido")
		return
	}
	if err := h.manage.Delete(r.Context(), id); err != nil {
		writeProductError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// AddImage añade una foto: archivo en el campo "image" (multipart) o
// {"url": "..."} en JSON.
//
//	@Router /admin/products/{id}/images [post]
func (h *ProductHandler) AddImage(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	if !ok {
		Error(w, http.StatusBadRequest, "id de producto inválido")
		return
	}

	var (
		img product.Image
		err error
	)
	if isMultipart(r) {
		var uploads []catalog.ImageUpload
		_, uploads, err = decodeProductForm(w, r)
		if err == nil && len(uploads) != 1 {
			err = errors.New("envía exactamente un archivo en el campo images")
		}
		if err != nil {
			Error(w, http.StatusBadRequest, err.Error())
			return
		}
		img, err = h.manage.AddImageUpload(r.Context(), id, uploads[0])
	} else {
		var body struct {
			URL string `json:"url"`
		}
		if derr := Decode(r, &body); derr != nil {
			Error(w, http.StatusBadRequest, "el cuerpo de la petición no es JSON válido")
			return
		}
		img, err = h.manage.AddImageURL(r.Context(), id, body.URL)
	}
	if err != nil {
		writeProductError(w, err)
		return
	}
	JSON(w, http.StatusCreated, productImageResponse{ID: img.ID, Position: img.Position, URL: img.URL})
}

// RemoveImage quita una foto del producto.
//
//	@Router /admin/products/{id}/images/{imageId} [delete]
func (h *ProductHandler) RemoveImage(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductID(r, "id")
	imageID, ok2 := parseProductID(r, "imageId")
	if !ok || !ok2 {
		Error(w, http.StatusBadRequest, "id inválido")
		return
	}
	if err := h.manage.RemoveImage(r.Context(), id, imageID); err != nil {
		writeProductError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func isMultipart(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "multipart/form-data"
}

const (
	productImagesField = "images"
	// productFormMemory cubre las 5 fotos de MaxImageBytes más los campos de texto.
	productFormMemory = product.MaxImages*catalog.MaxImageBytes + (1 << 20)
)

// decodeProductForm lee el alta en JSON o multipart. Los archivos se validan
// por sus bytes (catalog.NewImageUpload), no por el Content-Type que declara el
// cliente.
func decodeProductForm(w http.ResponseWriter, r *http.Request) (productBody, []catalog.ImageUpload, error) {
	if !isMultipart(r) {
		var body productBody
		if err := Decode(r, &body); err != nil {
			return body, nil, errors.New("el cuerpo de la petición no es JSON válido")
		}
		return body, nil, nil
	}

	r.Body = http.MaxBytesReader(w, r.Body, productFormMemory)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return productBody{}, nil, fmt.Errorf("el formulario supera el máximo permitido")
		}
		return productBody{}, nil, fmt.Errorf("no se pudo leer el formulario: %w", err)
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	body := productBody{
		Title:       strings.TrimSpace(r.FormValue("title")),
		Description: strings.TrimSpace(r.FormValue("description")),
		Status:      strings.TrimSpace(r.FormValue("status")),
		Language:    strings.TrimSpace(r.FormValue("language")),
		Game:        strings.TrimSpace(r.FormValue("game")),
		SaleType:    strings.TrimSpace(r.FormValue("sale_type")),
	}
	if raw := strings.TrimSpace(r.FormValue("allows_partial_payment")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return body, nil, errors.New("allows_partial_payment no es un booleano válido")
		}
		body.AllowsPartialPayment = v
	}
	if raw := strings.TrimSpace(r.FormValue("allows_store_credit")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return body, nil, errors.New("allows_store_credit no es un booleano válido")
		}
		body.AllowsStoreCredit = v
	}
	if raw := strings.TrimSpace(r.FormValue("presale_start_at")); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return body, nil, errors.New("presale_start_at no es una fecha válida")
		}
		body.PresaleStartAt = &t
	}
	if raw := strings.TrimSpace(r.FormValue("user_limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return body, nil, errors.New("user_limit debe ser un entero mayor a 0")
		}
		body.UserLimit = &n
	}
	if raw := strings.TrimSpace(r.FormValue("price_cop")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return body, nil, errors.New("price_cop no es un número válido")
		}
		body.PriceCOP = n
	}
	if raw := strings.TrimSpace(r.FormValue("stock")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return body, nil, errors.New("stock no es un número válido")
		}
		body.Stock = n
	}
	// category_ids repetido; la sola presencia del campo (aunque vacío) indica
	// que se mandaron categorías.
	if raw, ok := r.MultipartForm.Value["category_ids"]; ok {
		ids := make([]int64, 0, len(raw))
		for _, v := range raw {
			if v = strings.TrimSpace(v); v == "" {
				continue
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return body, nil, errors.New("category_ids no es una lista de ids válida")
			}
			ids = append(ids, n)
		}
		body.CategoryIDs = &ids
	}
	for _, u := range r.MultipartForm.Value["image_urls"] {
		if u = strings.TrimSpace(u); u != "" {
			body.ImageURLs = append(body.ImageURLs, u)
		}
	}

	files := r.MultipartForm.File[productImagesField]
	if len(files) > product.MaxImages {
		return body, nil, product.ErrTooManyImages
	}
	uploads := make([]catalog.ImageUpload, 0, len(files))
	for _, fh := range files {
		if fh.Size > catalog.MaxImageBytes {
			return body, nil, fmt.Errorf("la imagen %q supera el máximo de %d MB", fh.Filename, catalog.MaxImageBytes>>20)
		}
		f, err := fh.Open()
		if err != nil {
			return body, nil, fmt.Errorf("no se pudo leer el archivo de imagen: %w", err)
		}
		// Un byte por encima del tope para distinguir "cabía justo" de "se pasó".
		content, err := io.ReadAll(io.LimitReader(f, catalog.MaxImageBytes+1))
		f.Close()
		if err != nil {
			return body, nil, fmt.Errorf("no se pudo leer el archivo de imagen: %w", err)
		}
		up, err := catalog.NewImageUpload(content)
		if err != nil {
			return body, nil, err
		}
		uploads = append(uploads, up)
	}
	return body, uploads, nil
}
