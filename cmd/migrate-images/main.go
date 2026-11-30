package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

type imageRef struct {
	table string
	id    int64
	kind  string // url, icon_url, logo_url
	url   string
}

func main() {
	envFile := flag.String("env", ".env.railway", "archivo de variables")
	dryRun := flag.Bool("dry-run", false, "solo listar, sin descargar ni subir")
	limit := flag.Int("limit", 0, "máximo de imágenes a procesar (0 = todas)")
	flag.Parse()

	if _, err := os.Stat(*envFile); err == nil {
		_ = godotenv.Load(*envFile)
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		fatal("DATABASE_URL no está definida")
	}

	bucket := os.Getenv("S3_BUCKET")
	endpoint := strings.TrimRight(os.Getenv("S3_ENDPOINT"), "/")
	region := os.Getenv("S3_REGION")
	if region == "" {
		region = "auto"
	}
	publicBase := strings.TrimRight(os.Getenv("S3_PUBLIC_BASE_URL"), "/")
	accessKey := os.Getenv("S3_ACCESS_KEY_ID")
	secretKey := os.Getenv("S3_SECRET_ACCESS_KEY")
	forcePathStyle, _ := strconv.ParseBool(os.Getenv("S3_FORCE_PATH_STYLE"))

	if !*dryRun && (bucket == "" || endpoint == "" || publicBase == "" || accessKey == "" || secretKey == "") {
		fatal("faltan variables S3_* para migrar")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		fatal("conectar a la base: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		fatal("ping a la base: %v", err)
	}

	refs, err := loadRefs(ctx, pool)
	if err != nil {
		fatal("leer imágenes: %v", err)
	}
	if *limit > 0 && len(refs) > *limit {
		refs = refs[:*limit]
	}
	fmt.Printf("imágenes a migrar: %d\n", len(refs))

	client := newS3Client(ctx, endpoint, region, accessKey, secretKey, forcePathStyle)
	httpClient := &http.Client{Timeout: 90 * time.Second}
	ok, skipped, failed := 0, 0, 0

	for i, ref := range refs {
		prefix := fmt.Sprintf("[%d/%d] %s %d %s", i+1, len(refs), ref.table, ref.id, ref.kind)
		if strings.HasPrefix(ref.url, publicBase+"/") {
			skipped++
			continue
		}
		key, err := objectKeyFromSupabaseURL(ref.url)
		if err != nil {
			fmt.Printf("%s ERROR url: %v\n", prefix, err)
			failed++
			continue
		}
		newURL := publicBase + "/" + key

		if *dryRun {
			fmt.Printf("%s -> %s\n", prefix, key)
			ok++
			continue
		}

		contentType, body, err := download(ctx, httpClient, ref.url)
		if err != nil {
			fmt.Printf("%s ERROR descarga: %v\n", prefix, err)
			failed++
			continue
		}
		if err := putObject(ctx, client, bucket, key, contentType, body); err != nil {
			fmt.Printf("%s ERROR subida: %v\n", prefix, err)
			failed++
			continue
		}
		if err := updateURL(ctx, pool, ref, newURL); err != nil {
			fmt.Printf("%s ERROR update: %v\n", prefix, err)
			failed++
			continue
		}
		ok++
		if ok%10 == 0 {
			fmt.Printf("progreso: %d/%d\n", i+1, len(refs))
		}
	}

	fmt.Printf("FIN ok=%d skipped=%d failed=%d total=%d\n", ok, skipped, failed, len(refs))
	if failed > 0 {
		os.Exit(1)
	}
}

func loadRefs(ctx context.Context, pool *pgxpool.Pool) ([]imageRef, error) {
	var refs []imageRef
	rows, err := pool.Query(ctx, `
		SELECT id, url FROM product_images
		WHERE url ILIKE '%/storage/v1/object/public/%'
		ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r imageRef
		r.table = "product_images"
		r.kind = "url"
		if err := rows.Scan(&r.id, &r.url); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = pool.Query(ctx, `
		SELECT id, 'icon_url' AS kind, icon_url FROM games
		WHERE icon_url ILIKE '%/storage/v1/object/public/%'
		UNION ALL
		SELECT id, 'logo_url' AS kind, logo_url FROM games
		WHERE logo_url ILIKE '%/storage/v1/object/public/%'
		ORDER BY id, kind`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r imageRef
		r.table = "games"
		if err := rows.Scan(&r.id, &r.kind, &r.url); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, r)
	}
	rows.Close()
	return refs, rows.Err()
}

func objectKeyFromSupabaseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	const marker = "/storage/v1/object/public/"
	i := strings.Index(u.Path, marker)
	if i < 0 {
		return "", fmt.Errorf("URL sin prefijo de Supabase Storage")
	}
	rest := strings.TrimPrefix(u.Path[i+len(marker):], "/")
	if rest == "" {
		return "", fmt.Errorf("URL sin objeto")
	}
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", fmt.Errorf("URL sin clave de objeto")
	}
	return path.Clean(parts[1]), nil
}

func newS3Client(ctx context.Context, endpoint, region, accessKey, secretKey string, forcePathStyle bool) *s3.Client {
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")),
	)
	if err != nil {
		fatal("configurar S3: %v", err)
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = forcePathStyle
	})
}

func download(ctx context.Context, client *http.Client, rawURL string) (string, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, err
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(req.URL.Path))
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return contentType, body, nil
}

func putObject(ctx context.Context, client *s3.Client, bucket, key, contentType string, body []byte) error {
	_, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(bucket),
		Key:           aws.String(key),
		Body:          bytes.NewReader(body),
		ContentLength: aws.Int64(int64(len(body))),
		ContentType:   aws.String(contentType),
	})
	return err
}

func updateURL(ctx context.Context, pool *pgxpool.Pool, ref imageRef, newURL string) error {
	switch ref.table {
	case "product_images":
		_, err := pool.Exec(ctx, `UPDATE product_images SET url = $1 WHERE id = $2`, newURL, ref.id)
		return err
	case "games":
		column := "icon_url"
		if ref.kind == "logo_url" {
			column = "logo_url"
		}
		_, err := pool.Exec(ctx, `UPDATE games SET `+column+` = $1, updated_at = now() WHERE id = $2`, newURL, ref.id)
		return err
	default:
		return fmt.Errorf("tabla no soportada: %s", ref.table)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
