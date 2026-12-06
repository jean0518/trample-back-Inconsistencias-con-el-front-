package postgres

import (
	"context"
	"errors"
	"time"
	"trample-back/internal/domain/auth"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type UserRepository struct {
	db *pgxpool.Pool
}

func NewUserRepository(db *pgxpool.Pool) *UserRepository {
	return &UserRepository{db: db}
}

func (r *UserRepository) Create(ctx context.Context, user auth.User) (auth.User, error) {
	err := r.db.QueryRow(ctx,
		`INSERT INTO users (first_name, last_name, email, phone, password_hash, role)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id`,
		user.FirstName, user.LastName, user.Email, user.Phone, user.Password, user.Role,
	).Scan(&user.ID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return auth.User{}, auth.ErrEmailTaken
		}
		return auth.User{}, err
	}
	return user, nil
}

const userSelect = `
	SELECT u.id, u.first_name, u.last_name, u.email, COALESCE(u.phone, ''), u.password_hash,
	       u.role,
	       COALESCE((SELECT ARRAY_AGG(up.panel_code ORDER BY up.panel_code)
	                 FROM user_panels up WHERE up.user_id = u.id), '{}'),
	       u.status,
	       u.email_verified,
	       COALESCE(u.email_verify_token, ''),
	       COALESCE(u.email_verify_expires_at, '0001-01-01'::timestamptz),
	       COALESCE(u.password_reset_expires_at, '0001-01-01'::timestamptz),
	       u.role = 'admin' AND u.created_by IS NULL
	FROM users u
`

func (r *UserRepository) findOne(ctx context.Context, where string, arg any) (auth.User, error) {
	var u auth.User
	err := r.db.QueryRow(ctx, userSelect+where, arg).Scan(
		&u.ID, &u.FirstName, &u.LastName, &u.Email, &u.Phone, &u.Password, &u.Role, &u.Permissions, &u.Status,
		&u.EmailVerified, &u.EmailVerifyToken, &u.EmailVerifyExpiresAt, &u.PasswordResetExpiresAt, &u.IsDirectAdmin,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.User{}, auth.ErrUserNotFound
	}
	return u, err
}

func (r *UserRepository) FindByEmail(ctx context.Context, email string) (auth.User, error) {
	return r.findOne(ctx, ` WHERE u.email = $1`, email)
}

// UpdatePhone guarda el teléfono de contacto del cliente.
func (r *UserRepository) UpdatePhone(ctx context.Context, id, phone string) error {
	tag, err := r.db.Exec(ctx,
		`UPDATE users SET phone = $1, updated_at = now() WHERE id = $2`, phone, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return auth.ErrUserNotFound
	}
	return nil
}

func (r *UserRepository) FindByID(ctx context.Context, id string) (auth.User, error) {
	return r.findOne(ctx, ` WHERE u.id = $1`, id)
}

func (r *UserRepository) FindByEmailVerifyToken(ctx context.Context, token string) (auth.User, error) {
	return r.findOne(ctx, ` WHERE u.email_verify_token = $1`, token)
}

func (r *UserRepository) SetEmailVerifyToken(ctx context.Context, id, token string, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx,
		`UPDATE users SET email_verify_token = $1, email_verify_expires_at = $2, updated_at = now() WHERE id = $3`,
		token, expiresAt, id)
	return err
}

func (r *UserRepository) MarkEmailVerified(ctx context.Context, id string) error {
	_, err := r.db.Exec(ctx,
		`UPDATE users SET email_verified = TRUE, email_verify_token = NULL, email_verify_expires_at = NULL, updated_at = now() WHERE id = $1`,
		id)
	return err
}

func (r *UserRepository) FindByPasswordResetToken(ctx context.Context, tokenHash string) (auth.User, error) {
	return r.findOne(ctx, ` WHERE u.password_reset_token_hash = $1`, tokenHash)
}

func (r *UserRepository) SetPasswordResetToken(ctx context.Context, id, tokenHash string, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx,
		`UPDATE users SET password_reset_token_hash = $1, password_reset_expires_at = $2, updated_at = now() WHERE id = $3`,
		tokenHash, expiresAt, id)
	return err
}

// ConsumePasswordResetToken valida y gasta el token en un solo UPDATE, así dos
// peticiones con el mismo enlace no pueden cambiar la contraseña dos veces.
func (r *UserRepository) ConsumePasswordResetToken(ctx context.Context, tokenHash, passwordHash string, now time.Time) error {
	tag, err := r.db.Exec(ctx,
		`UPDATE users
		 SET password_hash = $1, password_reset_token_hash = NULL, password_reset_expires_at = NULL,
		     email_verified = TRUE, email_verify_token = NULL, email_verify_expires_at = NULL, updated_at = now()
		 WHERE password_reset_token_hash = $2 AND password_reset_expires_at > $3`,
		passwordHash, tokenHash, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return auth.ErrUserNotFound
	}
	return nil
}

// ListAdminEmails devuelve los correos de los usuarios con rol admin. El rol del
// El staff vive en users con un rol distinto de customer.
// (mismo criterio que userSelect).
func (r *UserRepository) ListAdminEmails(ctx context.Context) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT u.email
		FROM users u
		WHERE u.role = $1
		  AND u.email <> ''
		ORDER BY u.email
	`, auth.RoleAdmin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var emails []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		emails = append(emails, e)
	}
	return emails, rows.Err()
}
