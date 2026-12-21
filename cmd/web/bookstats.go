package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/jesarx/pirateca/internal/store"
)

// bookStatsView son las estadísticas de un libro que ve SOLO el admin en
// la página del libro. Nunca se arman sin sesión (ver bookDetailHandler)
// y la página sale con Cache-Control: private, no-store.
type bookStatsView struct {
	Stats      store.BookStats
	Err        string
	Bars       []bookStatBar
	HasDaily   bool
	Conversion string // descargas / vistas en 30 días
	Referrers  []referrerHitView
	AddedAgo   string
	PDFSize    string
	CoverSize  string
	InfoHash   string
	Torrent    *transmissionTorrent
	TorrentNA  string // por qué no se pudo consultar transmission
	Uploaded   string
	// Las descargas del 14 al 21 de diciembre de 2026 quedaron infladas
	// por el error del volcado (corregido); avisarlo si caen en la gráfica.
	Inflated bool
}

type bookStatBar struct {
	Label        string
	DownloadsPct float64
	ViewsPct     float64
	Tooltip      string
}

var inflatedFrom = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
var inflatedTo = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)

func (app *application) bookStats(r *http.Request, book *store.Book, files bookFiles) *bookStatsView {
	v := &bookStatsView{AddedAgo: humanizeSince(time.Since(book.CreatedAt))}

	if book.Filename != "" {
		stats, err := app.store.GetBookStats(r.Context(), book.Filename, "/books/"+book.Slug)
		if err != nil {
			app.logger.Error("book stats", "slug", book.Slug, "error", err.Error())
			v.Err = "No se pudieron cargar las estadísticas: " + err.Error()
		}
		v.Stats = stats
	}

	// Gráfica de 30 días: descargas y vistas en barras pareadas, cada
	// serie escalada contra el máximo común para que sean comparables.
	var max int64
	for _, d := range v.Stats.Daily {
		if d.Downloads > max {
			max = d.Downloads
		}
		if d.Views > max {
			max = d.Views
		}
		if d.Downloads > 0 && !d.Day.Before(inflatedFrom) && !d.Day.After(inflatedTo) {
			v.Inflated = true
		}
	}
	v.HasDaily = max > 0
	for i, d := range v.Stats.Daily {
		label := ""
		if i%5 == 0 || i == len(v.Stats.Daily)-1 {
			label = fmt.Sprintf("%d %s", d.Day.Day(), spanishMonths[d.Day.Month()-1])
		}
		v.Bars = append(v.Bars, bookStatBar{
			Label:        label,
			DownloadsPct: barPct(d.Downloads, max),
			ViewsPct:     barPct(d.Views, max),
			Tooltip: fmt.Sprintf("%d de %s: %d vistas, %d descargas",
				d.Day.Day(), spanishMonths[d.Day.Month()-1], d.Views, d.Downloads),
		})
	}
	if v.Stats.Views.Last30 > 0 {
		v.Conversion = fmt.Sprintf("%.0f%%", float64(v.Stats.Downloads.Last30)/float64(v.Stats.Views.Last30)*100)
	}
	v.Referrers = buildRecentReferrers(v.Stats.Referrers)

	if files.PDF {
		v.PDFSize = fileSize(app.uploadPath("pdfs", book.Filename+".pdf"))
	}
	if files.Cover {
		v.CoverSize = fileSize(app.uploadPath("covers", book.Filename+".jpg"))
	}

	// Estado de la siembra: con un límite corto para que la página del
	// libro no se cuelgue si transmission no responde.
	if files.Torrent {
		hash, err := torrentInfoHash(app.uploadPath("torrents", book.Filename+".pdf.torrent"))
		switch {
		case err != nil:
			v.TorrentNA = "no se pudo leer el .torrent: " + err.Error()
		case app.transmission == nil:
			v.InfoHash = hash
			v.TorrentNA = "la conexión con transmission está desactivada"
		default:
			v.InfoHash = hash
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			t, err := app.transmission.findTorrent(ctx, hash)
			cancel()
			if err != nil {
				v.TorrentNA = err.Error()
			} else if t == nil {
				v.TorrentNA = "transmission no tiene este torrent cargado: no se está sembrando"
			} else {
				v.Torrent = t
				v.Uploaded = humanBytes(t.UploadedEver)
			}
		}
	}
	return v
}

func fileSize(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return humanBytes(info.Size())
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
