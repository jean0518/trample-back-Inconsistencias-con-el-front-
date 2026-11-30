package s3

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"trample-back/internal/domain/catalog"
	"trample-back/internal/ports/out"
)

// Storage sube imágenes a un bucket compatible con S3 (Cloudflare R2,
// Backblaze B2, MinIO, etc.). Las claves conservan el mismo esquema que
// Supabase (cards/, products/, games/) para que migrar los objetos existentes
// sea una copia directa.
type Storage struct {
	client    *s3.Client
	bucket    string
	publicURL string
}

// NewStorage devuelve nil si falta configuración, para que el backend pueda
// seguir arrancando con el fallback de la base.
func NewStorage(endpoint, region, bucket, accessKey, secretKey, publicBaseURL string, forcePathStyle bool) out.ImageStorage {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	region = strings.TrimSpace(region)
	bucket = strings.TrimSpace(bucket)
	publicBaseURL = strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	if endpoint == "" || bucket == "" || accessKey == "" || secretKey == "" || publicBaseURL == "" {
		return nil
	}
	if region == "" {
		region = "auto"
	}

	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")),
	)
	if err != nil {
		return nil
	}

	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = forcePathStyle
	})

	return &Storage{client: client, bucket: bucket, publicURL: publicBaseURL}
}

func extensionByContentType(contentType string) string {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/png":
		return "png"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	default:
		return "bin"
	}
}

func objectPathFor(prefix string, id int64, extension string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s/%d/%d.%s", prefix, id, time.Now().UnixMilli(), extension)
	}
	return fmt.Sprintf("%s/%d/%d-%s.%s", prefix, id, time.Now().UnixMilli(), hex.EncodeToString(buf[:]), extension)
}

func (s *Storage) PublicURL(objectKey string) string {
	return s.publicURL + "/" + strings.TrimLeft(objectKey, "/")
}

func (s *Storage) Put(ctx context.Context, cardID int64, upload catalog.ImageUpload) (string, error) {
	return s.put(ctx, objectPathFor("cards", cardID, extensionByContentType(upload.ContentType)), upload)
}

func (s *Storage) PutProductImage(ctx context.Context, productID int64, upload catalog.ImageUpload) (string, error) {
	return s.put(ctx, objectPathFor("products", productID, extensionByContentType(upload.ContentType)), upload)
}

func (s *Storage) PutGameImage(ctx context.Context, gameID int64, kind string, upload catalog.ImageUpload) (string, error) {
	return s.put(ctx, objectPathFor(fmt.Sprintf("games/%s", kind), gameID, extensionByContentType(upload.ContentType)), upload)
}

func (s *Storage) put(ctx context.Context, objectKey string, upload catalog.ImageUpload) (string, error) {
	if len(upload.Content) == 0 {
		return "", fmt.Errorf("la imagen está vacía")
	}
	contentType := upload.ContentType
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(objectKey),
		Body:          bytes.NewReader(upload.Content),
		ContentLength: aws.Int64(int64(len(upload.Content))),
		ContentType:   aws.String(contentType),
	})
	if err != nil {
		return "", fmt.Errorf("subir imagen a S3: %w", err)
	}
	return s.PublicURL(objectKey), nil
}
