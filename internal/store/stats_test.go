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
	for _, table := range []string{"downloads", "visits", "visitor_countries", "referrers", "referrer_hits", "book_views"} {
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

// TestLookupCountries comprueba la búsqueda de rangos con datos sintéticos
// (el mismo formato que carga deploy/import-geoip.sh). Usa rangos de
// documentación (RFC 5737 / RFC 3849) que no existen en DB-IP.
func TestLookupCountries(t *testing.T) {
	s, db := testStore(t)
	cleanup := func() {
		db.Exec(`DELETE FROM ip_country_ranges WHERE start_ip << '192.0.2.0/24' OR start_ip << '198.51.100.0/24' OR start_ip << '2001:db8::/32'`)
	}
	cleanup()
	t.Cleanup(cleanup)
	if _, err := db.Exec(`INSERT INTO ip_country_ranges (start_ip, end_ip, country) VALUES
		('192.0.2.0','192.0.2.127','MX'),
		('192.0.2.128','192.0.2.255','AR'),
		('198.51.100.0','198.51.100.255','US'),
		('2001:db8::','2001:db8::ffff','ES')`); err != nil {
		t.Fatal(err)
	}
	got, err := s.LookupCountries(context.Background(), []string{"192.0.2.5", "192.0.2.200", "198.51.100.7", "2001:db8::1", "192.0.2.127", "203.0.113.1"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"192.0.2.5": "MX", "192.0.2.200": "AR", "198.51.100.7": "US", "2001:db8::1": "ES", "192.0.2.127": "MX"}
	for ip, c := range want {
		if got[ip] != c {
			t.Errorf("%s: %q, se esperaba %q", ip, got[ip], c)
		}
	}
	if c := got["203.0.113.1"]; c != "" {
		t.Errorf("203.0.113.1 no está en ningún rango, dio %q", c)
	}
}

// TestGetOrCreateIgnoresAccentsAndCase: escribir un autor o editorial sin
// acentos o con otras mayúsculas reutiliza el existente.
func TestGetOrCreateIgnoresAccentsAndCase(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	cleanup := func() {
		db.Exec(`DELETE FROM authors WHERE unaccent(lower(last_name)) = 'prueba marquez'`)
		db.Exec(`DELETE FROM publishers WHERE unaccent(lower(name)) = 'editorial prueba'`)
	}
	cleanup()
	t.Cleanup(cleanup)

	a1, err := s.GetOrCreateAuthor(ctx, "Gabriel", "Prueba Márquez")
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.GetOrCreateAuthor(ctx, " gabriel ", "prueba  marquez")
	if err != nil {
		t.Fatal(err)
	}
	if a1.ID != a2.ID || a2.LastName != "Prueba Márquez" {
		t.Errorf("se creó otro autor: %+v vs %+v", a1, a2)
	}
	a3, err := s.GetOrCreateAuthor(ctx, "Gabriela", "Prueba Márquez")
	if err != nil {
		t.Fatal(err)
	}
	if a3.ID == a1.ID {
		t.Error("un nombre distinto debe ser otro autor")
	}

	p1, err := s.GetOrCreatePublisher(ctx, "Editorial Prueba")
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.GetOrCreatePublisher(ctx, "EDITORIAL PRUEBA")
	if err != nil {
		t.Fatal(err)
	}
	if p1.ID != p2.ID {
		t.Errorf("se creó otra editorial: %d vs %d", p1.ID, p2.ID)
	}
}

func TestBookStats(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if err := s.RecordBookViews(ctx, map[DayFile]int64{
		{Day: today, Filename: "libro_a"}:                     5,
		{Day: today.AddDate(0, 0, -3), Filename: "libro_a"}:   2,
		{Day: today.AddDate(0, 0, -100), Filename: "libro_a"}: 7,
		{Day: today, Filename: "otro"}:                        9,
	}); err != nil {
		t.Fatal(err)
	}
	// Un segundo volcado suma, no reemplaza.
	if err := s.RecordBookViews(ctx, map[DayFile]int64{{Day: today, Filename: "libro_a"}: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDownloads(ctx, map[DayFile]int64{{Day: today, Filename: "libro_a"}: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO referrer_hits (host, url, path) VALUES
		('www.google.com', 'https://www.google.com/', '/books/libro-a'),
		('reddit.com', 'https://reddit.com/r/x', '/books/otro')`); err != nil {
		t.Fatal(err)
	}

	bs, err := s.GetBookStats(ctx, "libro_a", "/books/libro-a")
	if err != nil {
		t.Fatal(err)
	}
	if bs.Views.Today != 6 || bs.Views.Last7 != 8 || bs.Views.Total != 15 {
		t.Errorf("vistas = %+v", bs.Views)
	}
	if bs.Downloads.Today != 3 || bs.Downloads.Total != 3 {
		t.Errorf("descargas = %+v", bs.Downloads)
	}
	if len(bs.Daily) != 30 {
		t.Fatalf("serie de %d días, se esperaban 30", len(bs.Daily))
	}
	if last := bs.Daily[29]; last.Views != 6 || last.Downloads != 3 {
		t.Errorf("último día = %+v", last)
	}
	if len(bs.Referrers) != 1 || bs.Referrers[0].Host != "www.google.com" {
		t.Errorf("referrers = %+v", bs.Referrers)
	}
	if bs.FirstView.IsZero() {
		t.Error("falta la fecha de la primera vista")
	}
}
