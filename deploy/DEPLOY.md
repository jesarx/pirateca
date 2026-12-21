# Deploy de Pirateca en el VPS

Guía copy-paste. Supuestos: Debian/Ubuntu, nginx y PostgreSQL ya
instalados, la base `pirateca` existente con los datos actuales, y los
archivos de `uploads/` del servicio viejo disponibles. Ajusta rutas,
usuario de Postgres y dominio donde haga falta.

## 1. Paquetes del sistema

```sh
sudo apt update
sudo apt install -y golang libimage-exiftool-perl transmission-cli imagemagick
```

(Si el Go de los repos es viejo, instala desde https://go.dev/dl/ — se
necesita Go 1.24+.)

## 2. Usuario y directorios

```sh
sudo useradd --system --home /opt/pirateca --shell /usr/sbin/nologin pirateca
sudo mkdir -p /opt/pirateca/uploads/{covers,pdfs,epubs,torrents,torrentadded}
```

Copia los archivos existentes del servicio viejo. El rsync NO borra el
origen: los archivos quedan idénticos (fechas y permisos incluidos) en
la ruta nueva, y el original intacto hasta la limpieza final. Se
excluyen los scripts sueltos que vivían ahí (`convert_pdfs.sh`,
`torrs.sh`), que ya no se usan:

```sh
sudo rsync -a --exclude='*.sh' /home/jesarx/qumran-api/uploads/ /opt/pirateca/uploads/
sudo chown -R pirateca:pirateca /opt/pirateca
```

(Es seguro re-ejecutarlo; solo copia lo que falte. `epubs/` no existe en
el origen — queda la carpeta vacía recién creada, y no pasa nada.)

**⚠ transmission**: el cliente de torrents siembra los PDFs desde las
rutas viejas. Después de copiar, actualiza en su configuración el
watch-dir a `/opt/pirateca/uploads/torrentadded` y el directorio de
datos a `/opt/pirateca/uploads/pdfs` (en Transmission:
`watch-dir` y `download-dir` en settings.json, o re-agrega los torrents
apuntando a la ruta nueva y verifica los datos). Hazlo ANTES de borrar
el uploads viejo, y comprueba que siga sembrando.

## 3. Compilar y colocar el binario

En el VPS (o compila en tu máquina con `GOOS=linux GOARCH=amd64 make build`
y súbelo con scp):

```sh
git clone https://github.com/jesarx/pirateca.git /opt/pirateca-src
cd /opt/pirateca-src
make tailwind && make build
sudo cp bin/pirateca /opt/pirateca/pirateca
sudo chown pirateca:pirateca /opt/pirateca/pirateca
```

## 4. Migraciones de base de datos

Hay que aplicar la 15 (corrige la rotación de slugs), la 16 (visitas),
la 17 (descargas), la 18 (origen del tráfico) y la 19 (países). La 14 es un no-op
documental, pero es seguro correrla. `schema_migrations` del VPS está en
11 con cambios manuales aplicados; el último comando lo sincroniza a 19
por si algún día usas golang-migrate.

```sh
cd /opt/pirateca-src
sudo -u postgres psql -d pirateca -f migrations/000014_sync_real_schema.up.sql
sudo -u postgres psql -d pirateca -f migrations/000015_fix_slug_rotation.up.sql
sudo -u postgres psql -d pirateca -f migrations/000016_create_visits.up.sql
sudo -u postgres psql -d pirateca -f migrations/000017_create_downloads.up.sql
sudo -u postgres psql -d pirateca -f migrations/000018_create_referrers.up.sql
sudo -u postgres psql -d pirateca -f migrations/000019_create_visitor_countries.up.sql
sudo -u postgres psql -d pirateca -f migrations/000020_create_book_views.up.sql
sudo -u postgres psql -d pirateca -c "UPDATE schema_migrations SET version = 20, dirty = false;"
```

Dale permisos al usuario de la app sobre las tablas nuevas (usa el
usuario de Postgres que tengas en el DSN):

```sh
sudo -u postgres psql -d pirateca -c "GRANT ALL ON visits, downloads, referrers, referrer_hits, visitor_countries, ip_country_ranges, book_views TO TU_USUARIO_DE_DB;"
sudo -u postgres psql -d pirateca -c "GRANT USAGE, SELECT ON SEQUENCE referrer_hits_id_seq TO TU_USUARIO_DE_DB;"
```

## 5. Configuración

```sh
sudo tee /etc/pirateca.env > /dev/null <<'EOF'
PIRATECA_DB_DSN=postgres://TU_USUARIO_DE_DB:TU_PASSWORD@localhost/pirateca?sslmode=disable
PIRATECA_SESSION_SECRET=CAMBIA-ESTO-POR-32+CARACTERES-ALEATORIOS
EOF
sudo chmod 600 /etc/pirateca.env
```

Genera un secret decente con: `openssl rand -base64 48`

### Dejar de sembrar al eliminar un libro

Al eliminar un libro desde el dashboard, la app le pide a
transmission-daemon que quite ese torrent (y solo ese, por su info
hash). Para eso habla con su RPC en `http://127.0.0.1:9091` — el mismo
que usa `transmission-remote`. Si tu transmission pide usuario y
contraseña (lo normal en Debian/Ubuntu: `rpc-authentication-required`
en settings.json), agrégalos al env:

```sh
sudo tee -a /etc/pirateca.env > /dev/null <<'EOF'
PIRATECA_TRANSMISSION_USER=tu-usuario-rpc
PIRATECA_TRANSMISSION_PASS=tu-contraseña-rpc
EOF
sudo systemctl restart pirateca
```

Son los mismos que usas con `transmission-remote -n usuario:contraseña`
(`rpc-username` en settings.json; si no recuerdas la contraseña, edita
`rpc-password` en settings.json con el daemon detenido: transmission la
vuelve a cifrar al arrancar). Si el RPC está en otro puerto, usa
`PIRATECA_TRANSMISSION_URL=http://127.0.0.1:PUERTO/transmission/rpc`.

Si la app no puede hablar con transmission, el borrado igual se hace
(el PDF desaparece, así que ya no se puede sembrar) y la página de
resultado te da el comando exacto para quitar el torrent a mano.

### Autollenado por ISBN (opcional, recomendado)

El botón «Autollenar por ISBN» consulta desde el servidor Google Books y
OpenLibrary. Sin API key, Google comparte una cuota diaria entre todos
los que la usan sin key y a menudo responde «cuota agotada»; con una key
propia (gratis, 1,000 consultas al día) funciona siempre:

1. https://console.cloud.google.com → crea un proyecto.
2. «APIs y servicios» → «Biblioteca» → habilita **Books API**.
3. «Credenciales» → «Crear credenciales» → «Clave de API».

```sh
echo 'PIRATECA_GOOGLE_BOOKS_KEY=TU_CLAVE' | sudo tee -a /etc/pirateca.env > /dev/null
sudo systemctl restart pirateca
```

### Países de los visitantes (opcional)

Para que el panel de países del dashboard muestre algo más que «Sin
identificar», carga la base gratuita IP → país (DB-IP Lite, CC-BY):

```sh
sudo bash deploy/import-geoip.sh
```

Se actualiza cada mes; con volver a correrlo una o dos veces al año
basta. Las IPs de los visitantes **no se guardan nunca**: se resuelven a
país en memoria y se descartan.

La IP que se usa es la de la conexión (`X-Real-IP`, que pone nginx), no
la primera de `X-Forwarded-For`, que el cliente puede inventar. Si algún
día pones Cloudflare delante, define `PIRATECA_COUNTRY_HEADER=CF-IPCountry`
para usar su país; sin un proxy así, esa cabecera no se lee.

Para comprobar que los países del dashboard cuadran con los logs de
nginx (cruza las IPs en una tabla temporal, no guarda ninguna):

```sh
sudo bash deploy/verify-countries.sh      # últimos 7 días
```

Para recalcular desde los logs de nginx las visitas, países y descargas
de días pasados que quedaron mal (vista previa primero; `--aplicar`
respalda las tablas antes de reemplazar):

```sh
sudo bash deploy/rebuild-stats.sh
sudo bash deploy/rebuild-stats.sh --aplicar DESDE HASTA   # fechas AAAA-MM-DD
```

## 6. Servicio systemd

```sh
sudo cp deploy/pirateca.service /etc/systemd/system/pirateca.service
sudo systemctl daemon-reload
sudo systemctl enable --now pirateca
systemctl status pirateca
curl -s http://127.0.0.1:4000/health   # debe responder: ok
```

## 7. nginx

```sh
sudo cp deploy/nginx-pirateca.conf /etc/nginx/sites-available/pirateca
sudo ln -s /etc/nginx/sites-available/pirateca /etc/nginx/sites-enabled/pirateca
# Desactiva los sitios del stack viejo (frontend Next + api) cuando
# confirmes que todo funciona:
# sudo rm /etc/nginx/sites-enabled/EL-SITIO-VIEJO
sudo nginx -t && sudo systemctl reload nginx
```

TLS con certbot (si el dominio ya apuntaba aquí, reutiliza el cert):

```sh
sudo certbot --nginx -d pirateca.com -d www.pirateca.com
```

## 8. Verificación y limpieza

```sh
curl -sI https://pirateca.com/books | head -1        # 200
curl -sI https://pirateca.com/ | head -1             # 301 → /books
```

Entra a https://pirateca.com/admin/login con tu email y contraseña de
siempre (los de la tabla users). Sube un libro de prueba y bórralo.

Cuando todo esté verificado (catálogo, descargas, portadas, login,
subir/borrar un libro de prueba, y transmission sembrando desde la ruta
nueva), limpia el stack viejo:

```sh
# Servicios viejos (ajusta los nombres reales de tus units)
sudo systemctl disable --now EL-SERVICIO-DE-LA-API-VIEJA
sudo systemctl disable --now EL-SERVICIO-DE-NEXTJS
sudo rm /etc/systemd/system/EL-SERVICIO-DE-LA-API-VIEJA.service \
        /etc/systemd/system/EL-SERVICIO-DE-NEXTJS.service
sudo systemctl daemon-reload

# Sitios viejos de nginx
sudo rm /etc/nginx/sites-enabled/EL-SITIO-VIEJO
sudo nginx -t && sudo systemctl reload nginx

# Directorios viejos (¡solo cuando confirmes que /opt/pirateca/uploads
# tiene todo y transmission ya apunta ahí!)
rm -rf ~/qumran-api ~/qumran-web
```

## Actualizaciones futuras

El clon vive en `/opt/pirateca-src` — **no en `/tmp`**, que el sistema
limpia al reiniciar. Con el script:

```sh
cd /opt/pirateca-src && sudo bash deploy/update.sh
```

Hace `git pull`, avisa si hay migraciones nuevas (y se detiene para que
las apliques), recompila, reinicia el servicio y comprueba `/health`.

A mano es lo mismo en cinco pasos:

```sh
cd /opt/pirateca-src && git pull
make build                     # 'make css' va incluido
sudo systemctl stop pirateca
sudo cp bin/pirateca /opt/pirateca/pirateca
sudo systemctl start pirateca
```

Si el clon se perdió (por ejemplo, porque estaba en `/tmp`), vuelve a
clonarlo — no se pierde nada, el código fuente es desechable; los datos
viven en Postgres y en `/opt/pirateca/uploads`:

```sh
sudo git clone https://github.com/jesarx/pirateca.git /opt/pirateca-src
sudo chown -R "$USER" /opt/pirateca-src
cd /opt/pirateca-src && make tailwind
```
