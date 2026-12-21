package store

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

// Estas pruebas necesitan una base PostgreSQL con las migraciones
// aplicadas; se saltan si no hay PIRATECA_TEST_DSN. Ejemplo:
//
//	PIRATECA_TEST_DSN='postgres://postgres:postgres@localhost/pirateca_test?sslmode=disable' go test ./internal/store
func testStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("PIRATECA_TEST_DSN")
	if dsn == "" {
		t.Skip("PIRATECA_TEST_DSN no definido")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, table := range []string{"downloads", "visits", "visitor_countries", "referrers", "referrer_hits"} {
		if _, err := db.Exec("DELETE FROM " + table); err != nil {
			t.Fatal(err)
		}
	}
	return New(db), db
}

func downloadCount(t *testing.T, db *sql.DB, day, file string) int64 {
	t.Helper()
	var n int64
	err := db.QueryRow(`SELECT COALESCE(SUM(count), 0) FROM downloads WHERE day = $1 AND filename = $2`, day, file).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRecordDownloadsSums(t *testing.T) {
	s, db := testStore(t)
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()

	counts := map[DayFile]int64{
		{Day: day, Filename: "Uno"}:  3,
		{Day: day, Filename: "Dos"}:  5,
		{Day: day, Filename: "Cero"}: 0,
	}
	if err := s.RecordDownloads(ctx, counts); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDownloads(ctx, map[DayFile]int64{{Day: day, Filename: "Uno"}: 2}); err != nil {
		t.Fatal(err)
	}
	if got := downloadCount(t, db, "2026-12-18", "Uno"); got != 5 {
		t.Errorf("Uno = %d, want 5", got)
	}
	if got := downloadCount(t, db, "2026-12-18", "Dos"); got != 5 {
		t.Errorf("Dos = %d, want 5", got)
	}
	var rows int
	db.QueryRow(`SELECT COUNT(*) FROM downloads WHERE filename = 'Cero'`).Scan(&rows)
	if rows != 0 {
		t.Error("no debe guardar contadores en cero")
	}
	if err := s.RecordDownloads(ctx, nil); err != nil {
		t.Errorf("mapa vacío: %v", err)
	}
}

// TestRecordDownloadsTimeoutWritesNothing reproduce el error que infló
// las descargas en diciembre de 2026: el volcado se queda sin tiempo a
// la mitad y el flush reintenta el lote completo. Ahora el volcado es
// atómico: tras el timeout no debe quedar NADA escrito, y el reintento
// debe contar cada descarga exactamente una vez.
func TestRecordDownloadsTimeoutWritesNothing(t *testing.T) {
	s, db := testStore(t)
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

	// Fila que otra transacción mantiene bloqueada: cualquier escritura
	// sobre ella espera hasta agotar su tiempo.
	if _, err := db.Exec(`INSERT INTO downloads (day, filename, count) VALUES ('2026-12-18', 'Bloqueado', 10)`); err != nil {
		t.Fatal(err)
	}
	locker, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// Liberar el bloqueo aunque la prueba falle, o las siguientes se
	// quedarían esperando esa fila.
	defer locker.Rollback()
	if _, err := locker.Exec(`SELECT 1 FROM downloads WHERE day = '2026-12-18' AND filename = 'Bloqueado' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}

	counts := map[DayFile]int64{}
	for _, f := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		counts[DayFile{Day: day, Filename: f}] = 1
	}
	counts[DayFile{Day: day, Filename: "Bloqueado"}] = 1

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	err = s.RecordDownloads(ctx, counts)
	cancel()
	if err == nil {
		t.Fatal("se esperaba timeout con la fila bloqueada")
	}

	// Nada a medias: ninguno de los archivos libres quedó escrito.
	var written int64
	db.QueryRow(`SELECT COALESCE(SUM(count), 0) FROM downloads WHERE filename <> 'Bloqueado'`).Scan(&written)
	if written != 0 {
		t.Fatalf("tras el timeout quedaron %d descargas escritas a medias", written)
	}

	// Se libera el bloqueo y el flush reintenta el MISMO lote, como hace
	// la app; varias veces, como pasaba cada 30 s.
	locker.Rollback()
	if err := s.RecordDownloads(context.Background(), counts); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"A", "H"} {
		if got := downloadCount(t, db, "2026-12-18", f); got != 1 {
			t.Errorf("%s = %d, want 1 (contado una sola vez)", f, got)
		}
	}
	if got := downloadCount(t, db, "2026-12-18", "Bloqueado"); got != 11 {
		t.Errorf("Bloqueado = %d, want 11", got)
	}
}

func TestRecordVisitsAndCountries(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	if err := s.RecordVisits(ctx, map[time.Time]int64{day: 7}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordVisits(ctx, map[time.Time]int64{day: 3}); err != nil {
		t.Fatal(err)
	}
	var visits int64
	db.QueryRow(`SELECT count FROM visits WHERE day = '2026-12-20'`).Scan(&visits)
	if visits != 10 {
		t.Errorf("visits = %d, want 10", visits)
	}

	if err := s.RecordCountries(ctx, map[DayCountry]int64{{Day: day, Country: "MX"}: 4, {Day: day, Country: "ES"}: 2}); err != nil {
		t.Fatal(err)
	}
	var mx int64
	db.QueryRow(`SELECT count FROM visitor_countries WHERE day = '2026-12-20' AND country = 'MX'`).Scan(&mx)
	if mx != 4 {
		t.Errorf("MX = %d, want 4", mx)
	}
}

func TestRecordReferrers(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	seen := time.Date(2026, 12, 20, 15, 4, 5, 0, time.UTC)

	hits := []ReferrerHit{
		{SeenAt: seen, Host: "Google", URL: "https://www.google.com/", Path: "/books"},
		{SeenAt: seen.Add(time.Minute), Host: "Twitter / X", URL: "https://t.co/", Path: "/books/x"},
	}
	if err := s.RecordReferrers(ctx, map[DayHost]int64{{Day: day, Host: "Google"}: 2}, hits); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordReferrers(ctx, map[DayHost]int64{{Day: day, Host: "Google"}: 1}, nil); err != nil {
		t.Fatal(err)
	}

	var google int64
	db.QueryRow(`SELECT count FROM referrers WHERE day = '2026-12-20' AND host = 'Google'`).Scan(&google)
	if google != 3 {
		t.Errorf("Google = %d, want 3", google)
	}

	var n int
	var gotSeen time.Time
	db.QueryRow(`SELECT COUNT(*), MIN(seen_at) FROM referrer_hits`).Scan(&n, &gotSeen)
	if n != 2 || !gotSeen.Equal(seen) {
		t.Errorf("hits = %d, seen_at = %v; want 2, %v", n, gotSeen, seen)
	}
}
