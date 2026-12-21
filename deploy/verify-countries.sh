#!/bin/bash
# Compara los países del dashboard con los que salen de los logs de nginx,
# para comprobar que el conteo de países es correcto. Correr EN EL VPS:
#
#   sudo bash deploy/verify-countries.sh          # últimos 7 días
#   sudo bash deploy/verify-countries.sh 3        # últimos 3 días
#
# Las IPs se cruzan con ip_country_ranges en una tabla TEMPORAL de
# Postgres que desaparece al terminar: no se guarda ninguna IP. El
# resultado se imprime solo en esta terminal.
#
# Qué muestra:
#   1. Países según nginx (peticiones GET de páginas con respuesta 200,
#      sin la red Tor), con y sin los bots que se anuncian como tales.
#   2. Países según el dashboard (tabla visitor_countries) en el mismo
#      periodo.
#   3. Las redes /24 que más páginas piden: si las de arriba son de
#      centros de datos (Google Cloud, AWS, Hetzner…), son scrapers.
set -euo pipefail

DAYS="${1:-7}"
[[ "$DAYS" =~ ^[0-9]+$ ]] || { echo "Uso: verify-countries.sh [DÍAS]" >&2; exit 1; }
DB="${PIRATECA_DB:-pirateca}"
LOGDIR="${PIRATECA_NGINX_LOGS:-/var/log/nginx}"

mapfile -t FILES < <(find "$LOGDIR" -maxdepth 1 -name 'access.log*' -mtime "-$((DAYS + 1))" | sort)
if [ "${#FILES[@]}" -eq 0 ]; then
	echo "No encontré logs en $LOGDIR" >&2
	exit 1
fi
echo "==> Leyendo ${#FILES[@]} archivo(s) de log de los últimos $DAYS días"

# Fechas aceptadas en el formato de nginx (21/Dec/2026), de hoy hacia atrás.
DATES=$(for i in $(seq 0 $((DAYS - 1))); do LC_ALL=C date -d "-$i days" +%d/%b/%Y; done | paste -sd' ')

# Formato "combined": IP - - [fecha] "GET /ruta HTTP/1.1" 200 123 "referer" "UA"
# Salida: ip<TAB>es_bot (t/f) — una línea por página vista.
extract() {
	for f in "${FILES[@]}"; do
		case "$f" in *.gz) zcat -f "$f" ;; *) cat "$f" ;; esac
	done | awk -F'"' -v dates="$DATES" '
	BEGIN { n = split(dates, ds, " "); for (i = 1; i <= n; i++) ok[ds[i]] = 1 }
	{
		split($1, a, " "); ip = a[1]
		if (ip == "127.0.0.1" || ip == "::1") next          # Tor (onion)
		# [21/Dec/2026:10:00:00 -0600] → 21/Dec/2026
		if (!match($1, /\[[0-9]+\/[A-Za-z]+\/[0-9]+/)) next
		if (!(substr($1, RSTART + 1, RLENGTH - 1) in ok)) next
		split($2, req, " "); method = req[1]; path = req[2]
		split($3, st, " "); if (st[1] != "200" || method != "GET") next
		sub(/\?.*/, "", path)
		if (path !~ /^\/($|books|authors|publishers|tags|manifest|contact|news)/) next
		ua = tolower($6)
		bot = (ua == "" || ua == "-" || ua ~ /bot|crawl|spider|slurp|scrap|fetch|archiv|headless|curl|wget|python|go-http|java\/|okhttp|axios|node|libwww|httpclient|preview|facebookexternalhit|monitor|scan|feed/) ? "t" : "f"
		print ip "\t" bot
	}'
}

# Las IPs pasan por una tubería directo a una tabla temporal: nunca se
# escriben en un archivo.
RESOLVE="CREATE TEMP TABLE resolved AS
SELECT h.ip, h.bot,
       COALESCE((SELECT r.country FROM ip_country_ranges r
                 WHERE r.start_ip <= h.ip AND r.end_ip >= h.ip
                 ORDER BY r.start_ip DESC LIMIT 1), '??') AS country
FROM hits h;"

Q1="SELECT country,
       count(*)                                  AS todas,
       count(*) FILTER (WHERE NOT bot)           AS sin_bots_declarados,
       count(DISTINCT ip) FILTER (WHERE NOT bot) AS ips_distintas
FROM resolved GROUP BY country ORDER BY sin_bots_declarados DESC LIMIT 15;"

Q2="SELECT country, sum(count) AS visitas
FROM visitor_countries
WHERE day > current_date - $DAYS
GROUP BY country ORDER BY visitas DESC LIMIT 15;"

Q3="SELECT set_masklen(ip::cidr, CASE WHEN family(ip) = 4 THEN 24 ELSE 48 END) AS red,
       country, count(*) AS paginas
FROM resolved WHERE NOT bot
GROUP BY 1, 2 ORDER BY paginas DESC LIMIT 20;"

echo "==> Calculando…"
extract | sudo -u postgres psql -d "$DB" -X -q -v ON_ERROR_STOP=1 -P footer=off \
	-c "CREATE TEMP TABLE hits (ip inet, bot boolean);" \
	-c '\copy hits FROM pstdin' \
	-c "$RESOLVE" \
	-c '\echo' -c '\echo === 1. Países según nginx (top 15) ===' -c "$Q1" \
	-c '\echo' -c '\echo === 2. Países según el dashboard, mismo periodo (top 15) ===' -c "$Q2" \
	-c '\echo' -c '\echo === 3. Redes /24 con más páginas (sin bots declarados) ===' -c "$Q3"
