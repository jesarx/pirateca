package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"flag"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jesarx/pirateca/internal/store"
	_ "github.com/lib/pq"
)

type config struct {
	addr string
	env  string
	db   struct {
		dsn string
	}
	uploadsDir    string
	sessionSecret string
	baseURL       string
	onionAddress  string
	transmission  struct {
		url  string
		user string
		pass string
	}
	isbnGoogleKey string
	countryHeader string
}

type application struct {
	config        config
	logger        *slog.Logger
	db            *sql.DB
	store         *store.Store
	templates     map[string]*template.Template
	sessionSecret []byte
	visits        *visitCounter
	downloads     *downloadCounter
	bookViews     *downloadCounter // vistas de la página de cada libro, por filename
	referrers     *referrerCounter
	countries     *countryCounter
	transmission  *transmissionClient
	isbn          *isbnLookup
}

func main() {
	var cfg config

	flag.StringVar(&cfg.addr, "addr", ":4000", "HTTP listen address")
	flag.StringVar(&cfg.env, "env", "development", "Environment (development|production)")
	flag.StringVar(&cfg.db.dsn, "db-dsn", os.Getenv("PIRATECA_DB_DSN"), "PostgreSQL DSN")
	flag.StringVar(&cfg.uploadsDir, "uploads-dir", "./uploads", "Directory with covers, pdfs, epubs and torrents")
	flag.StringVar(&cfg.sessionSecret, "session-secret", os.Getenv("PIRATECA_SESSION_SECRET"), "Secret for signing session cookies (min 32 chars)")
	baseURLDefault := os.Getenv("PIRATECA_BASE_URL")
	if baseURLDefault == "" {
		baseURLDefault = "https://pirateca.com"
	}
	flag.StringVar(&cfg.baseURL, "base-url", baseURLDefault, "Public base URL (for canonical links, sitemap and Open Graph)")
	flag.StringVar(&cfg.onionAddress, "onion-address", os.Getenv("PIRATECA_ONION_ADDRESS"), "Tor onion address (e.g. abc...xyz.onion); enables the Onion-Location header and shows it on the site")
	transmissionURL := os.Getenv("PIRATECA_TRANSMISSION_URL")
	if transmissionURL == "" {
		transmissionURL = "http://127.0.0.1:9091/transmission/rpc"
	}
	flag.StringVar(&cfg.transmission.url, "transmission-url", transmissionURL, "transmission-daemon RPC URL, used to stop seeding deleted books (\"off\" disables it)")
	flag.StringVar(&cfg.transmission.user, "transmission-user", os.Getenv("PIRATECA_TRANSMISSION_USER"), "transmission-daemon RPC user")
	flag.StringVar(&cfg.transmission.pass, "transmission-pass", os.Getenv("PIRATECA_TRANSMISSION_PASS"), "transmission-daemon RPC password")
	flag.StringVar(&cfg.isbnGoogleKey, "google-books-key", os.Getenv("PIRATECA_GOOGLE_BOOKS_KEY"), "Optional Google Books API key for the ISBN autofill")
	flag.StringVar(&cfg.countryHeader, "country-header", os.Getenv("PIRATECA_COUNTRY_HEADER"), "Header with the visitor's country set by a trusted proxy (e.g. CF-IPCountry behind Cloudflare); empty = resolve from the IP")
	flag.Parse()
	cfg.baseURL = strings.TrimRight(cfg.baseURL, "/")
	// Se acepta con o sin esquema y barra final: por dentro se guarda
	// como host pelado.
	cfg.onionAddress = strings.TrimRight(cfg.onionAddress, "/")
	cfg.onionAddress = strings.TrimPrefix(strings.TrimPrefix(cfg.onionAddress, "http://"), "https://")

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	sessionSecret, err := decodeSessionSecret(cfg.sessionSecret)
	if err != nil {
		// Sin secret configurado se genera uno efímero: la app funciona,
		// pero las sesiones de admin mueren con cada reinicio.
		sessionSecret = make([]byte, 32)
		if _, err := rand.Read(sessionSecret); err != nil {
			logger.Error(err.Error())
			os.Exit(1)
		}
		logger.Warn("no valid session secret configured, using ephemeral secret (admin sessions reset on restart)")
	}

	templates, err := newTemplateCache()
	if err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}

	app := &application{
		config:        cfg,
		logger:        logger,
		templates:     templates,
		sessionSecret: sessionSecret,
		visits:        newVisitCounter(),
		downloads:     newDownloadCounter(),
		bookViews:     newDownloadCounter(),
		referrers:     newReferrerCounter(),
		countries:     newCountryCounter(),
		transmission:  newTransmissionClient(cfg.transmission.url, cfg.transmission.user, cfg.transmission.pass),
		isbn:          newISBNLookup(cfg.isbnGoogleKey),
	}

	// El DSN es opcional durante el desarrollo del esqueleto; las páginas
	// que consultan la base de datos fallarán con 500 si no se configura.
	if cfg.db.dsn != "" {
		db, err := openDB(cfg.db.dsn)
		if err != nil {
			logger.Error(err.Error())
			os.Exit(1)
		}
		defer db.Close()
		app.db = db
		app.store = store.New(db)
		logger.Info("database connection pool established")
	} else {
		logger.Warn("no db-dsn provided, running without database")
	}

	srv := &http.Server{
		Addr:    cfg.addr,
		Handler: app.routes(),
		// ReadTimeout cubre la lectura del cuerpo completo: la subida de un
		// PDF desde el dashboard es una lectura, así que debe ser generoso
		// (un PDF de decenas de MB por una conexión de subida lenta tarda
		// más de unos pocos segundos). ReadHeaderTimeout mantiene la
		// protección anti-slowloris sobre los encabezados de toda petición.
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       5 * time.Minute,
		WriteTimeout:      5 * time.Minute, // descargas y subidas de PDFs grandes
		IdleTimeout:       time.Minute,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}

	// Apagado ordenado: en SIGINT/SIGTERM se drenan las conexiones y se
	// hace un último flush del contador de visitas.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	flusherDone := make(chan struct{})
	go func() {
		app.startVisitFlusher(ctx)
		close(flusherDone)
	}()

	go func() {
		<-ctx.Done()
		logger.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()

	// Se registra al arrancar para poder confirmar de un vistazo, con
	// journalctl, si el servicio onion quedó bien configurado.
	if cfg.onionAddress != "" {
		logger.Info("onion service configured", "address", cfg.onionAddress)
	} else {
		logger.Info("no onion service configured (set PIRATECA_ONION_ADDRESS to announce one)")
	}

	logger.Info("starting server", "addr", cfg.addr, "env", cfg.env)
	err = srv.ListenAndServe()
	if err != nil && err != http.ErrServerClosed {
		logger.Error(err.Error())
		os.Exit(1)
	}
	stop()
	<-flusherDone
	logger.Info("server stopped")
}

func openDB(dsn string) (*sql.DB, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}

	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(25)
	db.SetConnMaxIdleTime(15 * time.Minute)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}

	return db, nil
}
