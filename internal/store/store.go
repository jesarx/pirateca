// Package store contiene el acceso a datos contra el esquema PostgreSQL
// existente (tablas books, authors, publishers, users).
package store

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/lib/pq"
)

var (
	ErrNotFound     = errors.New("store: record not found")
	ErrEditConflict = errors.New("store: edit conflict")
	ErrHasBooks     = errors.New("store: record still has books associated")
	ErrDuplicate    = errors.New("store: duplicate record")
)

type Store struct {
	db *sql.DB
}

func New(db *sql.DB) *Store {
	return &Store{db: db}
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}

// foldSQL envuelve una expresión SQL para compararla sin mayúsculas,
// acentos ni espacios de más (requiere la extensión unaccent).
func foldSQL(expr string) string {
	return "lower(unaccent(regexp_replace(btrim(" + expr + "), '\\s+', ' ', 'g')))"
}

// CleanName quita espacios al principio y al final y junta los repetidos.
func CleanName(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
