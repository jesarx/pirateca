#!/bin/bash
# Recalcula visitas, países y descargas de días pasados a partir de los
# logs de nginx, para reemplazar los datos que quedaron mal:
#
#   - Del ~14 de diciembre de 2026 hasta el deploy del arreglo, los
#     volcados que se cortaban a la mitad se volvían a sumar enteros:
#     descargas (y, en menor medida, países y visitas) multiplicadas.
#   - Hasta ese mismo deploy, el país salía del X-Forwarded-For que manda
#     el cliente (falsificable), no de la IP real.
#
# Correr EN EL VPS. Primero SIN --aplicar: solo muestra la comparación.
#
#   sudo bash deploy/rebuild-stats.sh                 # ver: todos los días que cubren los logs
#   sudo bash deploy/rebuild-stats.sh 2026-12-14      # ver: desde esa fecha
#   sudo bash deploy/rebuild-stats.sh 2026-12-14 2026-12-20
#   sudo bash deploy/rebuild-stats.sh --aplicar 2026-12-14 2026-12-20
#
# Con --aplicar guarda antes un respaldo de las tres tablas en
# /var/backups y luego reemplaza esos días en una sola transacción.
#
# Nunca toca el día de hoy (UTC) ni días que los logs no cubren completos:
# el de hoy se sigue contando en vivo; para corregir el día del deploy,
# córrelo mañana.
#
# Privacidad: las IPs solo pasan por tablas TEMPORALES de Postgres (se
# borran al terminar) y por una tubería; no se escriben en ningún archivo.
#
# Cómo cuenta (lo más parecido posible a la app, con lo que hay en el log):
#   - Visita: GET con respuesta 200 a una página pública (misma lista que
#     la app), de un User-Agent que no se declara bot.
#   - Descarga: GET a /pdfs con respuesta 200; los trozos 206 (descargas
#     por rangos) cuentan una vez por IP + navegador + archivo y día.
#   - País: el de la IP real de la conexión; 127.0.0.1 es la red Tor.
#   - Scrapers con User-Agent de navegador: una IP (que no sea Tor) que en
#     un día baja más de MAX_PDFS PDFs distintos o ve más de MAX_PAGES
#     páginas se descarta entera ese día. Ajustables por variable de
#     entorno; el informe muestra cuántas se descartaron.
#   - Lo que el log NO tiene y la app sí usa: Accept-Language y la sesión
#     de admin. Por eso estos números pueden quedar algo más altos que los
#     que la app cuenta desde el arreglo.
set -euo pipefail

APPLY=0
if [ "${1:-}" = "--aplicar" ]; then
	APPLY=1
	shift
fi
DESDE="${1:-1900-01-01}"
HASTA="${2:-2999-12-31}"
for d in "$DESDE" "$HASTA"; do
	[[ "$d" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || { echo "Fecha inválida: $d (usa AAAA-MM-DD)" >&2; exit 1; }
done

DB="${PIRATECA_DB:-pirateca}"
LOGDIR="${PIRATECA_NGINX_LOGS:-/var/log/nginx}"
MAX_PDFS="${MAX_PDFS:-30}"
MAX_PAGES="${MAX_PAGES:-500}"
[[ "$MAX_PDFS" =~ ^[0-9]+$ && "$MAX_PAGES" =~ ^[0-9]+$ ]] || { echo "MAX_PDFS y MAX_PAGES deben ser números" >&2; exit 1; }

mapfile -t FILES < <(find "$LOGDIR" -maxdepth 1 -name 'access.log*' | sort -V)
if [ "${#FILES[@]}" -eq 0 ]; then
	echo "No encontré logs en $LOGDIR" >&2
	exit 1
fi
echo "==> ${#FILES[@]} archivo(s) de log en $LOGDIR"

# Fallos de volcado registrados por la app, por día (UTC): indican qué
# días quedaron inflados.
echo
echo "=== Fallos de volcado en el journal (por día UTC) ==="
if command -v journalctl >/dev/null; then
	TZ=UTC journalctl -u pirateca --no-pager -o short-iso 2>/dev/null |
		grep -o '^[0-9-]*T.*failed to flush [a-z ]*' |
		sed -E 's/^([0-9-]+)T.*failed to flush ([a-z ]+)$/\1 \2/' |
		sort | uniq -c | awk '{printf "  %s  %-18s %6d\n", $2, $3" "$4, $1}' || true
else
	echo "  (journalctl no disponible)"
fi

# Una línea por petición relevante: ts<TAB>ip<TAB>tipo<TAB>clave<TAB>status<TAB>bot<TAB>ua
#   tipo v = página pública (clave = ruta), d = PDF (clave = nombre base).
extract() {
	for f in "${FILES[@]}"; do
		case "$f" in *.gz) zcat -f "$f" ;; *) cat "$f" ;; esac
	done | awk -F'"' '
	function public(p) {
		if (p == "/" || p == "/books" || p == "/authors" || p == "/publishers" || p == "/tags" || p == "/manifest" || p == "/contact") return 1
		return (p ~ /^\/(books|authors|publishers|news)\//)
	}
	{
		split($1, a, " "); ip = a[1]
		if (!match($1, /\[[^]]+\]/)) next
		ts = substr($1, RSTART + 1, RLENGTH - 2)
		split($2, req, " "); if (req[1] != "GET") next
		split($3, st, " "); status = st[1]
		path = req[2]; query = ""
		q = index(path, "?"); if (q) { query = substr(path, q + 1); path = substr(path, 1, q - 1) }
		if (path == "/pdfs" && (status == "200" || status == "206")) {
			if (!match(query, /(^|&)file=[^&]+\.pdf(&|$)/)) next
			key = substr(query, RSTART, RLENGTH); sub(/^&?file=/, "", key); sub(/\.pdf&?$/, "", key)
			kind = "d"
		} else if (status == "200" && public(path)) {
			key = path; kind = "v"
		} else next
		ua = $6; gsub(/[\\\t]/, "", ua); gsub(/[\\\t]/, "", key)
		l = tolower(ua)
		bot = (l == "" || l == "-" || l ~ /bot|crawl|spider|slurp|scrap|fetch|archiv|headless|curl|wget|python|go-http|java\/|okhttp|axios|node|libwww|httpclient|http-client|aiohttp|httpx|guzzle|phantom|selenium|puppeteer|playwright|lighthouse|pagespeed|gtmetrix|pingdom|uptime|monitor|check|preview|facebookexternalhit|whatsapp|embedly|nutch|zgrab|masscan|censys|nmap|scan|dataprovider|feed/) ? "t" : "f"
		print ts "\t" ip "\t" kind "\t" key "\t" status "\t" bot "\t" ua
	}'
}

read -r -d '' PREPARE <<SQL || true
CREATE TEMP TABLE raw (ts text, ip inet, kind text, key text, status int, bot boolean, ua text);
SQL

read -r -d '' ANALYZE <<SQL || true
CREATE TEMP TABLE hits AS
SELECT (to_timestamp(ts, 'DD/Mon/YYYY:HH24:MI:SS TZHTZM') AT TIME ZONE 'UTC')::date AS day,
       to_timestamp(ts, 'DD/Mon/YYYY:HH24:MI:SS TZHTZM') AS at,
       ip, kind, key, status, bot, ua
FROM raw;

-- Días completos que cubren los logs, dentro del rango pedido y nunca hoy.
CREATE TEMP TABLE span AS
SELECT greatest('$DESDE'::date, (min(at) AT TIME ZONE 'UTC')::date + 1) AS lo,
       least('$HASTA'::date, (now() AT TIME ZONE 'UTC')::date - 1, (max(at) AT TIME ZONE 'UTC')::date - 1) AS hi
FROM hits;

-- IPs que ese día se portaron como scraper (Tor nunca: comparte IP).
CREATE TEMP TABLE scrapers AS
SELECT day, ip,
       count(DISTINCT key) FILTER (WHERE kind = 'd') AS pdfs,
       count(*) FILTER (WHERE kind = 'v') AS pages
FROM hits, span
WHERE NOT bot AND day BETWEEN span.lo AND span.hi AND ip NOT IN ('127.0.0.1', '::1')
GROUP BY day, ip
HAVING count(DISTINCT key) FILTER (WHERE kind = 'd') > $MAX_PDFS
    OR count(*) FILTER (WHERE kind = 'v') > $MAX_PAGES;

CREATE TEMP TABLE good AS
SELECT h.* FROM hits h, span
WHERE NOT h.bot AND h.day BETWEEN span.lo AND span.hi
  AND NOT EXISTS (SELECT 1 FROM scrapers s WHERE s.day = h.day AND s.ip = h.ip);

CREATE TEMP TABLE new_visits AS
SELECT day, count(*)::bigint AS count FROM good WHERE kind = 'v' GROUP BY day;

CREATE TEMP TABLE new_downloads AS
SELECT day, key AS filename,
       (count(*) FILTER (WHERE status = 200)
        + count(DISTINCT (ip, ua)) FILTER (WHERE status = 206 AND NOT EXISTS (
            SELECT 1 FROM good g2 WHERE g2.kind = 'd' AND g2.status = 200 AND g2.day = g.day
              AND g2.ip = g.ip AND g2.ua = g.ua AND g2.key = g.key)))::bigint AS count
FROM good g WHERE kind = 'd' GROUP BY day, key;

CREATE TEMP TABLE ipc AS
SELECT ip,
       CASE WHEN ip IN ('127.0.0.1', '::1') THEN 'TOR'
            ELSE COALESCE((SELECT r.country FROM ip_country_ranges r
                           WHERE r.start_ip <= d.ip AND r.end_ip >= d.ip
                           ORDER BY r.start_ip DESC LIMIT 1), '??') END AS country
FROM (SELECT DISTINCT ip FROM good WHERE kind = 'v') d;

CREATE TEMP TABLE new_countries AS
SELECT g.day, c.country, count(*)::bigint AS count
FROM good g JOIN ipc c USING (ip) WHERE g.kind = 'v' GROUP BY g.day, c.country;
SQL

read -r -d '' R_RANGE <<SQL || true
SELECT 'Días que se recalculan: ' || COALESCE(lo::text, '—') || ' a ' || COALESCE(hi::text, '—')
       || CASE WHEN lo > hi OR lo IS NULL THEN '  (NINGUNO: los logs no cubren días completos en ese rango)' ELSE '' END AS rango
FROM span;
SQL

read -r -d '' R_DAYS <<SQL || true
SELECT d::date AS dia,
       COALESCE((SELECT count FROM visits v WHERE v.day = d), 0) AS visitas_db,
       COALESCE((SELECT count FROM new_visits n WHERE n.day = d), 0) AS visitas_logs,
       COALESCE((SELECT sum(count) FROM downloads x WHERE x.day = d), 0) AS descargas_en_db,
       COALESCE((SELECT sum(count) FROM new_downloads n WHERE n.day = d), 0) AS descargas_logs,
       COALESCE(round(100.0 * (SELECT sum(count) FILTER (WHERE country = 'US') FROM visitor_countries c WHERE c.day = d)
                / NULLIF((SELECT sum(count) FROM visitor_countries c WHERE c.day = d), 0)), 0) AS pct_us_db,
       COALESCE(round(100.0 * (SELECT sum(count) FILTER (WHERE country = 'US') FROM new_countries c WHERE c.day = d)
                / NULLIF((SELECT sum(count) FROM new_countries c WHERE c.day = d), 0)), 0) AS pct_us_logs,
       (SELECT count(*) FROM scrapers s WHERE s.day = d) AS ips_scraper
FROM span, generate_series(span.lo, span.hi, '1 day') d
ORDER BY d;
SQL

read -r -d '' R_COUNTRIES <<SQL || true
WITH dbc AS (
  SELECT country, sum(count) AS n FROM visitor_countries, span WHERE day BETWEEN span.lo AND span.hi GROUP BY country
), lgc AS (
  SELECT country, sum(count) AS n FROM new_countries GROUP BY country
)
SELECT COALESCE(l.country, d.country) AS pais,
       COALESCE(d.n, 0) AS en_db,
       round(100.0 * COALESCE(d.n, 0) / NULLIF((SELECT sum(n) FROM dbc), 0), 1) AS pct_db,
       COALESCE(l.n, 0) AS logs,
       round(100.0 * COALESCE(l.n, 0) / NULLIF((SELECT sum(n) FROM lgc), 0), 1) AS pct_logs
FROM lgc l FULL JOIN dbc d USING (country)
ORDER BY COALESCE(l.n, 0) DESC LIMIT 12;
SQL

read -r -d '' R_SCRAPERS <<SQL || true
SELECT set_masklen(ip::cidr, CASE WHEN family(ip) = 4 THEN 24 ELSE 48 END) AS red,
       count(DISTINCT day) AS dias, sum(pdfs) AS pdfs, sum(pages) AS paginas
FROM scrapers GROUP BY 1 ORDER BY sum(pdfs) + sum(pages) DESC LIMIT 10;
SQL

read -r -d '' APPLYSQL <<SQL || true
BEGIN;
DELETE FROM visits USING span WHERE day BETWEEN span.lo AND span.hi;
INSERT INTO visits (day, count) SELECT day, count FROM new_visits;
DELETE FROM downloads USING span WHERE day BETWEEN span.lo AND span.hi;
INSERT INTO downloads (day, filename, count) SELECT day, filename, count FROM new_downloads WHERE count > 0;
DELETE FROM visitor_countries USING span WHERE day BETWEEN span.lo AND span.hi;
INSERT INTO visitor_countries (day, country, count) SELECT day, country, count FROM new_countries;
COMMIT;
SELECT 'Listo: se reemplazaron ' || (hi - lo + 1) || ' días (' || lo || ' a ' || hi || ').' AS resultado FROM span;
SQL

ARGS=(-P footer=off -c "$PREPARE" -c '\copy raw FROM pstdin' -c "$ANALYZE"
	-c "$R_RANGE" -c "$R_DAYS"
	-c '\echo' -c '\echo === Países en esos días: en la base vs. según los logs (top 12) ===' -c "$R_COUNTRIES"
	-c '\echo' -c '\echo === IPs descartadas como scrapers (redes /24 o /48, top 10) ===' -c "$R_SCRAPERS")

if [ "$APPLY" -eq 1 ]; then
	echo
	read -r -p "Se van a REEMPLAZAR visitas, países y descargas de esos días. ¿Seguir? [s/N] " ok
	[ "$ok" = "s" ] || [ "$ok" = "S" ] || { echo "Cancelado."; exit 1; }
	mkdir -p /var/backups
	BACKUP="/var/backups/pirateca-stats-$(date +%Y%m%d-%H%M%S).sql"
	sudo -u postgres pg_dump -d "$DB" --data-only -t visits -t downloads -t visitor_countries > "$BACKUP"
	chmod 600 "$BACKUP"
	echo "==> Respaldo: $BACKUP"
	ARGS+=(-c "$APPLYSQL")
fi

echo
echo "==> Leyendo logs y calculando (puede tardar un poco)…"
extract | sudo -u postgres psql -d "$DB" -X -q -v ON_ERROR_STOP=1 "${ARGS[@]}"

if [ "$APPLY" -eq 1 ]; then
	echo
	echo "Si algo no te convence, para volver atrás:"
	echo "  sudo -u postgres psql -d $DB -c 'TRUNCATE visits, downloads, visitor_countries;'"
	echo "  sudo -u postgres psql -d $DB < $BACKUP"
else
	echo
	echo "Esto fue solo una vista previa. Para aplicar, repite con --aplicar y el rango de fechas."
fi
