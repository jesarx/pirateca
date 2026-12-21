package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Author struct {
	ID       int64
	Name     string
	LastName string
	Slug     string
	Books    int
}

func (a Author) FullName() string {
	return strings.TrimSpace(a.Name + " " + a.LastName)
}

type AuthorFilters struct {
	Search   string
	Sort     string
	Page     int
	PageSize int
}

var authorSortSafelist = map[string]string{
	"last_name":   "a.last_name ASC",
	"-last_name":  "a.last_name DESC",
	"name":        "a.name ASC",
	"-name":       "a.name DESC",
	"book_count":  "book_count ASC",
	"-book_count": "book_count DESC",
}

func (f *AuthorFilters) normalize() {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > 100 {
		f.PageSize = 50
	}
	if _, ok := authorSortSafelist[f.Sort]; !ok {
		f.Sort = "last_name"
	}
}

func (s *Store) ListAuthors(ctx context.Context, f AuthorFilters) ([]Author, Metadata, error) {
	f.normalize()

	query := fmt.Sprintf(`
		SELECT
			count(*) OVER(),
			a.id, COALESCE(a.name, ''), a.last_name, a.slug,
			COUNT(DISTINCT b.id) AS book_count
		FROM authors a
		LEFT JOIN books b ON (b.auth_id = a.id OR b.auth2_id = a.id)
		WHERE ($1 = '' OR unaccent(COALESCE(a.name, '') || ' ' || a.last_name) ILIKE '%%' || unaccent($1) || '%%')
		GROUP BY a.id, a.name, a.last_name, a.slug
		ORDER BY %s, a.last_name ASC, a.id ASC
		LIMIT $2 OFFSET $3`,
		authorSortSafelist[f.Sort],
	)

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(ctx, query, f.Search, f.PageSize, (f.Page-1)*f.PageSize)
	if err != nil {
		return nil, Metadata{}, err
	}
	defer rows.Close()

	totalRecords := 0
	authors := []Author{}
	for rows.Next() {
		var a Author
		if err := rows.Scan(&totalRecords, &a.ID, &a.Name, &a.LastName, &a.Slug, &a.Books); err != nil {
			return nil, Metadata{}, err
		}
		authors = append(authors, a)
	}
	if err := rows.Err(); err != nil {
		return nil, Metadata{}, err
	}

	return authors, calculateMetadata(totalRecords, f.Page, f.PageSize), nil
}

// GetOrCreateAuthor busca por (name, last_name) — normalizando el nombre
// vacío, que en la tabla puede ser NULL o ” — y crea el autor si no
// existe. El slug lo genera el trigger authors_slug_trigger.
func (s *Store) GetOrCreateAuthor(ctx context.Context, name, lastName string) (*Author, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	name, lastName = CleanName(name), CleanName(lastName)

	// Coincidencia sin distinguir mayúsculas, acentos ni espacios: «garcia
	// marquez» encuentra a «García Márquez» en vez de crear un duplicado.
	// Si ya había duplicados, se queda con el que tiene más libros.
	var a Author
	err := s.db.QueryRowContext(ctx, `
		SELECT a.id, COALESCE(a.name, ''), a.last_name, a.slug
		FROM authors a
		WHERE `+foldSQL("COALESCE(a.name, '')")+` = `+foldSQL("$1")+`
		  AND `+foldSQL("a.last_name")+` = `+foldSQL("$2")+`
		ORDER BY (SELECT count(*) FROM books b WHERE b.auth_id = a.id OR b.auth2_id = a.id) DESC, a.id
		LIMIT 1`, name, lastName,
	).Scan(&a.ID, &a.Name, &a.LastName, &a.Slug)
	if err == nil {
		return &a, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	err = s.db.QueryRowContext(ctx, `
		INSERT INTO authors (name, last_name)
		VALUES (NULLIF($1, ''), $2)
		RETURNING id, COALESCE(name, ''), last_name, slug`, name, lastName,
	).Scan(&a.ID, &a.Name, &a.LastName, &a.Slug)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) GetAuthorByID(ctx context.Context, id int64) (*Author, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var a Author
	err := s.db.QueryRowContext(ctx, `
		SELECT id, COALESCE(name, ''), last_name, slug
		FROM authors WHERE id = $1`, id,
	).Scan(&a.ID, &a.Name, &a.LastName, &a.Slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &a, nil
}

func (s *Store) UpdateAuthor(ctx context.Context, id int64, name, lastName string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	// El trigger regenera el slug en cada UPDATE.
	result, err := s.db.ExecContext(ctx, `
		UPDATE authors SET name = NULLIF($1, ''), last_name = $2, version = version + 1
		WHERE id = $3`, name, lastName, id)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrDuplicate
		}
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAuthor solo borra autores sin libros asociados (como el API viejo).
func (s *Store) DeleteAuthor(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var books int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM books WHERE auth_id = $1 OR auth2_id = $1`, id,
	).Scan(&books)
	if err != nil {
		return err
	}
	if books > 0 {
		return ErrHasBooks
	}

	result, err := s.db.ExecContext(ctx, `DELETE FROM authors WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetAuthorBySlug(ctx context.Context, slug string) (*Author, error) {
	if slug == "" {
		return nil, ErrNotFound
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var a Author
	err := s.db.QueryRowContext(ctx, `
		SELECT id, COALESCE(name, ''), last_name, slug
		FROM authors
		WHERE slug = $1`, slug,
	).Scan(&a.ID, &a.Name, &a.LastName, &a.Slug)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &a, nil
}

// AuthorChoice es un autor existente para el autocompletado del
// formulario de libros.
type AuthorChoice struct {
	Name     string `json:"n"`
	LastName string `json:"l"`
	Books    int    `json:"b"`
}

// ListAuthorChoices devuelve todos los autores con su número de libros.
func (s *Store) ListAuthorChoices(ctx context.Context) ([]AuthorChoice, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(a.name, ''), a.last_name,
		       (SELECT count(*) FROM books b WHERE b.auth_id = a.id OR b.auth2_id = a.id)
		FROM authors a
		ORDER BY a.last_name, a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuthorChoice{}
	for rows.Next() {
		var c AuthorChoice
		if err := rows.Scan(&c.Name, &c.LastName, &c.Books); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
