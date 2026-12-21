package main

import (
	"net/http"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/jesarx/pirateca/internal/store"
)

// bookFormOptions son los autores, editoriales y etiquetas que ya existen,
// para que el formulario de libros los sugiera y avise antes de crear uno
// nuevo (así no aparecen «Garcia Marquez» y «García Márquez» como dos
// autores distintos). Va incrustado en la página como JSON.
type bookFormOptions struct {
	Authors    []store.AuthorChoice    `json:"authors"`
	Publishers []store.PublisherChoice `json:"publishers"`
	Tags       []tagChoice             `json:"tags"`
}

type tagChoice struct {
	Name  string `json:"n"`
	Books int    `json:"b"`
}

// bookFormOptions nunca falla: si la base no responde, el formulario
// funciona igual, solo que sin sugerencias.
func (app *application) bookFormOptions(r *http.Request) *bookFormOptions {
	opts := &bookFormOptions{}
	var err error
	if opts.Authors, err = app.store.ListAuthorChoices(r.Context()); err != nil {
		app.logger.Warn("book form: listing authors", "error", err.Error())
	}
	if opts.Publishers, err = app.store.ListPublisherChoices(r.Context()); err != nil {
		app.logger.Warn("book form: listing publishers", "error", err.Error())
	}
	tags, err := app.store.ListTags(r.Context())
	if err != nil {
		app.logger.Warn("book form: listing tags", "error", err.Error())
	}
	for _, t := range tags {
		opts.Tags = append(opts.Tags, tagChoice{t.Name, t.Books})
	}
	return opts
}

// canonicalizeTags reemplaza cada etiqueta por la ya existente que se
// escribe igual salvo acentos o mayúsculas («filosofia» → «filosofía»),
// y quita las que quedan repetidas tras el cambio.
func (app *application) canonicalizeTags(r *http.Request, f *bookForm) {
	if len(f.Tags) == 0 {
		return
	}
	existing, err := app.store.ListTags(r.Context())
	if err != nil {
		return // sin la lista, se guardan como se escribieron
	}
	f.Tags = canonicalTags(f.Tags, existing)
	f.TagsRaw = strings.Join(f.Tags, ", ")
}

func canonicalTags(tags []string, existing []store.Tag) []string {
	byKey := make(map[string]string, len(existing))
	for _, t := range existing {
		k := foldKey(t.Name)
		// Si ya hay variantes duplicadas, gana la que tiene más libros.
		if cur, ok := byKey[k]; !ok || bookCount(existing, cur) < t.Books {
			byKey[k] = t.Name
		}
	}
	out := make([]string, 0, len(tags))
	seen := map[string]bool{}
	for _, t := range tags {
		k := foldKey(t)
		if seen[k] {
			continue
		}
		seen[k] = true
		if canon, ok := byKey[k]; ok {
			t = canon
		}
		out = append(out, t)
	}
	return out
}

func bookCount(tags []store.Tag, name string) int {
	for _, t := range tags {
		if t.Name == name {
			return t.Books
		}
	}
	return 0
}

// foldKey normaliza un nombre para compararlo: sin acentos, en
// minúsculas y con los espacios juntados. Es el equivalente en Go del
// foldSQL del store (lower(unaccent(...))).
func foldKey(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	folded, _, err := transform.String(t, s)
	if err != nil {
		folded = s
	}
	return strings.ToLower(strings.Join(strings.Fields(folded), " "))
}
