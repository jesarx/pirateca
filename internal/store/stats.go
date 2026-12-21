package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// flushTimeout es el límite para cada volcado de contadores. Como cada
// volcado es atómico, agotarlo solo pospone el guardado al siguiente
// flush (30 s después); nunca deja conteos a medias.
const flushTimeout = 15 * time.Second

type CatalogStats struct {
	Books      int
	Authors    int
	Publishers int
	Tags       int
}

func (s *Store) GetCatalogStats(ctx context.Context) (CatalogStats, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var cs CatalogStats
	err := s.db.QueryRowContext(ctx, `
		SELECT
			(SELECT count(*) FROM books),
			(SELECT count(*) FROM authors),
			(SELECT count(*) FROM publishers),
			(SELECT count(DISTINCT tag) FROM books, UNNEST(tags) AS tag)`,
	).Scan(&cs.Books, &cs.Authors, &cs.Publishers, &cs.Tags)
	return cs, err
}

type DayCount struct {
	Day   time.Time
	Count int64
}

type MonthCount struct {
	Month time.Time
	Count int64
}

type VisitStats struct {
	Today  int64
	Last7  int64
	Last30 int64
	Total  int64
	Daily  []DayCount // últimos 30 días, incluye días en cero
}

// RecordVisits vuelca los contadores acumulados en memoria (día → n).
//
// Todos los días van en UNA sola sentencia, que es atómica: o se guardan
// todos o ninguno. Así, si falla (p. ej. por timeout) y el flush
// reintenta el lote completo, nada se cuenta dos veces. Ver flushTimeout.
func (s *Store) RecordVisits(ctx context.Context, counts map[time.Time]int64) error {
	var days []string
	var ns []int64
	for day, n := range counts {
		if n > 0 {
			days = append(days, day.Format("2006-01-02"))
			ns = append(ns, n)
		}
	}
	if len(days) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, flushTimeout)
	defer cancel()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO visits (day, count)
		SELECT * FROM unnest($1::date[], $2::bigint[])
		ON CONFLICT (day) DO UPDATE SET count = visits.count + EXCLUDED.count`,
		pq.Array(days), pq.Array(ns))
	return err
}

func (s *Store) GetVisitStats(ctx context.Context) (VisitStats, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var vs VisitStats
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(count) FILTER (WHERE day = CURRENT_DATE), 0),
			COALESCE(SUM(count) FILTER (WHERE day > CURRENT_DATE - 7), 0),
			COALESCE(SUM(count) FILTER (WHERE day > CURRENT_DATE - 30), 0),
			COALESCE(SUM(count), 0)
		FROM visits`,
	).Scan(&vs.Today, &vs.Last7, &vs.Last30, &vs.Total)
	if err != nil {
		return vs, err
	}

	// Serie diaria de los últimos 30 días con los huecos en cero.
	rows, err := s.db.QueryContext(ctx, `
		SELECT d::date, COALESCE(v.count, 0)
		FROM generate_series(CURRENT_DATE - 29, CURRENT_DATE, '1 day') AS d
		LEFT JOIN visits v ON v.day = d::date
		ORDER BY d`)
	if err != nil {
		return vs, err
	}
	defer rows.Close()

	for rows.Next() {
		var dc DayCount
		if err := rows.Scan(&dc.Day, &dc.Count); err != nil {
			return vs, err
		}
		vs.Daily = append(vs.Daily, dc)
	}
	return vs, rows.Err()
}

// RecordDownloads vuelca los contadores de descargas acumulados en
// memoria ((día, filename) → n), en una sola sentencia atómica.
//
// Antes se hacía un INSERT por archivo: si el límite de tiempo se agotaba
// a la mitad, los archivos ya escritos se volvían a sumar en el
// reintento. Con la base lenta eso se repitió cada 30 segundos durante
// días e infló las descargas a millones.
func (s *Store) RecordDownloads(ctx context.Context, counts map[DayFile]int64) error {
	var days, files []string
	var ns []int64
	for key, n := range counts {
		if n > 0 {
			days = append(days, key.Day.Format("2006-01-02"))
			files = append(files, key.Filename)
			ns = append(ns, n)
		}
	}
	if len(days) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, flushTimeout)
	defer cancel()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO downloads (day, filename, count)
		SELECT * FROM unnest($1::date[], $2::text[], $3::bigint[])
		ON CONFLICT (day, filename) DO UPDATE SET count = downloads.count + EXCLUDED.count`,
		pq.Array(days), pq.Array(files), pq.Array(ns))
	return err
}

// RecordBookViews vuelca las vistas de páginas de libros ((día, filename)
// → n), igual que RecordDownloads: una sola sentencia atómica.
func (s *Store) RecordBookViews(ctx context.Context, counts map[DayFile]int64) error {
	var days, files []string
	var ns []int64
	for key, n := range counts {
		if n > 0 {
			days = append(days, key.Day.Format("2006-01-02"))
			files = append(files, key.Filename)
			ns = append(ns, n)
		}
	}
	if len(days) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, flushTimeout)
	defer cancel()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO book_views (day, filename, count)
		SELECT * FROM unnest($1::date[], $2::text[], $3::bigint[])
		ON CONFLICT (day, filename) DO UPDATE SET count = book_views.count + EXCLUDED.count`,
		pq.Array(days), pq.Array(files), pq.Array(ns))
	return err
}

// BookStats son las estadísticas de un libro para el admin.
type BookStats struct {
	Downloads DownloadStats
	Views     DownloadStats // mismas ventanas: hoy, 7, 30 días y total
	Daily     []BookDay     // últimos 30 días, con huecos en cero
	Referrers []ReferrerHit // llegadas recientes desde otros sitios a su página
	FirstView time.Time     // primer día con vistas registradas (cero si nunca)
}

type BookDay struct {
	Day       time.Time
	Downloads int64
	Views     int64
}

// GetBookStats reúne descargas, vistas y orígenes de un libro.
func (s *Store) GetBookStats(ctx context.Context, filename, path string) (BookStats, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var bs BookStats
	windows := `
		SELECT
			COALESCE(SUM(count) FILTER (WHERE day = CURRENT_DATE), 0),
			COALESCE(SUM(count) FILTER (WHERE day > CURRENT_DATE - 7), 0),
			COALESCE(SUM(count) FILTER (WHERE day > CURRENT_DATE - 30), 0),
			COALESCE(SUM(count), 0)
		FROM %s WHERE filename = $1`
	d := &bs.Downloads
	if err := s.db.QueryRowContext(ctx, fmt.Sprintf(windows, "downloads"), filename).
		Scan(&d.Today, &d.Last7, &d.Last30, &d.Total); err != nil {
		return bs, err
	}
	v := &bs.Views
	if err := s.db.QueryRowContext(ctx, fmt.Sprintf(windows, "book_views"), filename).
		Scan(&v.Today, &v.Last7, &v.Last30, &v.Total); err != nil {
		return bs, err
	}
	var first sql.NullTime
	if err := s.db.QueryRowContext(ctx, `SELECT min(day) FROM book_views WHERE filename = $1`, filename).Scan(&first); err != nil {
		return bs, err
	}
	if first.Valid {
		bs.FirstView = first.Time
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT d::date,
		       COALESCE((SELECT count FROM downloads WHERE day = d::date AND filename = $1), 0),
		       COALESCE((SELECT count FROM book_views WHERE day = d::date AND filename = $1), 0)
		FROM generate_series(CURRENT_DATE - 29, CURRENT_DATE, '1 day') AS d
		ORDER BY d`, filename)
	if err != nil {
		return bs, err
	}
	defer rows.Close()
	for rows.Next() {
		var day BookDay
		if err := rows.Scan(&day.Day, &day.Downloads, &day.Views); err != nil {
			return bs, err
		}
		bs.Daily = append(bs.Daily, day)
	}
	if err := rows.Err(); err != nil {
		return bs, err
	}

	hits, err := s.db.QueryContext(ctx, `
		SELECT seen_at, host, url, path FROM referrer_hits
		WHERE path = $1 ORDER BY seen_at DESC LIMIT 10`, path)
	if err != nil {
		return bs, err
	}
	defer hits.Close()
	for hits.Next() {
		var h ReferrerHit
		if err := hits.Scan(&h.SeenAt, &h.Host, &h.URL, &h.Path); err != nil {
			return bs, err
		}
		bs.Referrers = append(bs.Referrers, h)
	}
	return bs, hits.Err()
}

// DayFile identifica el acumulador de descargas de un archivo en un día.
type DayFile struct {
	Day      time.Time
	Filename string
}

type DownloadStats struct {
	Today  int64
	Last7  int64
	Last30 int64
	Total  int64
}

func (s *Store) GetDownloadStats(ctx context.Context) (DownloadStats, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var ds DownloadStats
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(count) FILTER (WHERE day = CURRENT_DATE), 0),
			COALESCE(SUM(count) FILTER (WHERE day > CURRENT_DATE - 7), 0),
			COALESCE(SUM(count) FILTER (WHERE day > CURRENT_DATE - 30), 0),
			COALESCE(SUM(count), 0)
		FROM downloads`,
	).Scan(&ds.Today, &ds.Last7, &ds.Last30, &ds.Total)
	return ds, err
}

type BookDownloads struct {
	Title  string
	Slug   string
	Author string
	Count  int64
}

// GetTopDownloads devuelve los libros más descargados (histórico). Los
// registros de libros ya borrados no matchean el JOIN y quedan fuera.
func (s *Store) GetTopDownloads(ctx context.Context, limit int) ([]BookDownloads, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(ctx, `
		SELECT b.title, b.slug, TRIM(COALESCE(a.name, '') || ' ' || a.last_name), SUM(d.count) AS n
		FROM downloads d
		JOIN books b ON b.filename = d.filename
		JOIN authors a ON b.auth_id = a.id
		GROUP BY b.title, b.slug, a.name, a.last_name
		ORDER BY n DESC, b.title ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	top := []BookDownloads{}
	for rows.Next() {
		var bd BookDownloads
		if err := rows.Scan(&bd.Title, &bd.Slug, &bd.Author, &bd.Count); err != nil {
			return nil, err
		}
		top = append(top, bd)
	}
	return top, rows.Err()
}

// DayCountry identifica el acumulador de visitas de un país en un día.
type DayCountry struct {
	Day     time.Time
	Country string
}

type CountryCount struct {
	Country string
	Count   int64
}

// LookupCountries resuelve un lote de IPs a su país usando la tabla de
// rangos. Las que no caen en ningún rango no aparecen en el resultado.
func (s *Store) LookupCountries(ctx context.Context, ips []string) (map[string]string, error) {
	if len(ips) == 0 {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(ctx, `
		SELECT host(ip.addr), (
			SELECT r.country FROM ip_country_ranges r
			WHERE r.start_ip <= ip.addr AND r.end_ip >= ip.addr
			ORDER BY r.start_ip DESC
			LIMIT 1
		)
		FROM unnest($1::inet[]) AS ip(addr)`, pq.Array(ips))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var ip string
		var country sql.NullString
		if err := rows.Scan(&ip, &country); err != nil {
			return nil, err
		}
		if country.Valid && country.String != "" {
			out[ip] = country.String
		}
	}
	return out, rows.Err()
}

// HasGeoIPData indica si la tabla de rangos está cargada.
func (s *Store) HasGeoIPData(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var exists bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM ip_country_ranges LIMIT 1)`).Scan(&exists)
	return exists, err
}

// RecordCountries vuelca los contadores por país, en una sola sentencia
// atómica (ver RecordDownloads).
func (s *Store) RecordCountries(ctx context.Context, counts map[DayCountry]int64) error {
	var days, countries []string
	var ns []int64
	for key, n := range counts {
		if n > 0 {
			days = append(days, key.Day.Format("2006-01-02"))
			countries = append(countries, key.Country)
			ns = append(ns, n)
		}
	}
	if len(days) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, flushTimeout)
	defer cancel()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO visitor_countries (day, country, count)
		SELECT * FROM unnest($1::date[], $2::text[], $3::bigint[])
		ON CONFLICT (day, country) DO UPDATE SET count = visitor_countries.count + EXCLUDED.count`,
		pq.Array(days), pq.Array(countries), pq.Array(ns))
	return err
}

// GetTopCountries devuelve los países con más visitas. Con days > 0 se
// limita a esa ventana de días; con 0, es el histórico completo.
func (s *Store) GetTopCountries(ctx context.Context, days, limit int) ([]CountryCount, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	query := `
		SELECT country, SUM(count) AS n
		FROM visitor_countries
		WHERE ($1 = 0 OR day > CURRENT_DATE - $1::int)
		GROUP BY country
		ORDER BY n DESC, country ASC
		LIMIT $2`

	rows, err := s.db.QueryContext(ctx, query, days, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []CountryCount{}
	for rows.Next() {
		var cc CountryCount
		if err := rows.Scan(&cc.Country, &cc.Count); err != nil {
			return nil, err
		}
		out = append(out, cc)
	}
	return out, rows.Err()
}

// DayHost identifica el acumulador de referrers de un host en un día.
type DayHost struct {
	Day  time.Time
	Host string
}

type ReferrerCount struct {
	Host  string
	Count int64
}

type ReferrerHit struct {
	SeenAt time.Time
	Host   string
	URL    string
	Path   string
}

// maxReferrerHits es cuántos hits recientes se conservan; los más
// viejos se podan en cada flush para que la tabla no crezca sin fin.
const maxReferrerHits = 500

// RecordReferrers vuelca los contadores por host y los hits recientes en
// UNA transacción: si algo falla no queda nada escrito, y el reintento no
// duplica conteos ni hits.
func (s *Store) RecordReferrers(ctx context.Context, counts map[DayHost]int64, hits []ReferrerHit) error {
	var days, hosts []string
	var ns []int64
	for key, n := range counts {
		if n > 0 {
			days = append(days, key.Day.Format("2006-01-02"))
			hosts = append(hosts, key.Host)
			ns = append(ns, n)
		}
	}
	if len(days) == 0 && len(hits) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, flushTimeout)
	defer cancel()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if len(days) > 0 {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO referrers (day, host, count)
			SELECT * FROM unnest($1::date[], $2::text[], $3::bigint[])
			ON CONFLICT (day, host) DO UPDATE SET count = referrers.count + EXCLUDED.count`,
			pq.Array(days), pq.Array(hosts), pq.Array(ns))
		if err != nil {
			return err
		}
	}

	if len(hits) > 0 {
		seen := make([]string, len(hits))
		hitHosts := make([]string, len(hits))
		urls := make([]string, len(hits))
		paths := make([]string, len(hits))
		for i, hit := range hits {
			seen[i] = hit.SeenAt.UTC().Format(time.RFC3339Nano)
			hitHosts[i], urls[i], paths[i] = hit.Host, hit.URL, hit.Path
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO referrer_hits (seen_at, host, url, path)
			SELECT * FROM unnest($1::timestamptz[], $2::text[], $3::text[], $4::text[])`,
			pq.Array(seen), pq.Array(hitHosts), pq.Array(urls), pq.Array(paths))
		if err != nil {
			return err
		}

		_, err = tx.ExecContext(ctx, `
			DELETE FROM referrer_hits
			WHERE id NOT IN (SELECT id FROM referrer_hits ORDER BY seen_at DESC, id DESC LIMIT $1)`,
			maxReferrerHits)
		if err != nil {
			return err
		}
	}

	return tx.Commit()
}

// GetTopReferrers devuelve los orígenes con más visitas (histórico).
func (s *Store) GetTopReferrers(ctx context.Context, limit int) ([]ReferrerCount, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(ctx, `
		SELECT host, SUM(count) AS n
		FROM referrers
		GROUP BY host
		ORDER BY n DESC, host ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	top := []ReferrerCount{}
	for rows.Next() {
		var rc ReferrerCount
		if err := rows.Scan(&rc.Host, &rc.Count); err != nil {
			return nil, err
		}
		top = append(top, rc)
	}
	return top, rows.Err()
}

// GetRecentReferrers devuelve los últimos enlaces por los que llegó
// alguien, del más reciente al más viejo.
func (s *Store) GetRecentReferrers(ctx context.Context, limit int) ([]ReferrerHit, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(ctx, `
		SELECT seen_at, host, url, path
		FROM referrer_hits
		ORDER BY seen_at DESC, id DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := []ReferrerHit{}
	for rows.Next() {
		var h ReferrerHit
		if err := rows.Scan(&h.SeenAt, &h.Host, &h.URL, &h.Path); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

type SitemapEntry struct {
	Path    string
	LastMod time.Time
}

// GetSitemapEntries devuelve las rutas públicas de libros, autores y
// editoriales para el sitemap.
func (s *Store) GetSitemapEntries(ctx context.Context) ([]SitemapEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(ctx, `
		SELECT '/books/' || slug, created_at FROM books WHERE slug IS NOT NULL
		UNION ALL
		SELECT '/authors/' || slug, created_at FROM authors WHERE slug IS NOT NULL
		UNION ALL
		SELECT '/publishers/' || slug, created_at FROM publishers WHERE slug IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []SitemapEntry
	for rows.Next() {
		var e SitemapEntry
		if err := rows.Scan(&e.Path, &e.LastMod); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// GetBooksPerMonth devuelve los libros agregados por mes en los últimos
// 12 meses, incluyendo meses en cero.
func (s *Store) GetBooksPerMonth(ctx context.Context) ([]MonthCount, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(ctx, `
		SELECT m, COALESCE(b.n, 0)
		FROM generate_series(
			date_trunc('month', CURRENT_DATE) - interval '11 months',
			date_trunc('month', CURRENT_DATE),
			'1 month') AS m
		LEFT JOIN (
			SELECT date_trunc('month', created_at) AS month, count(*) AS n
			FROM books GROUP BY 1
		) b ON b.month = m
		ORDER BY m`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var months []MonthCount
	for rows.Next() {
		var mc MonthCount
		if err := rows.Scan(&mc.Month, &mc.Count); err != nil {
			return nil, err
		}
		months = append(months, mc)
	}
	return months, rows.Err()
}
