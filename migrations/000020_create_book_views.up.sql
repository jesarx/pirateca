-- Vistas de la página de cada libro, por día. Como downloads, se guarda
-- el nombre base del archivo (books.filename) y no el id: así un libro
-- borrado entre dos volcados no hace fallar la inserción. Solo agregados:
-- ni IPs ni nada que identifique a quien visita.
CREATE TABLE IF NOT EXISTS book_views (
    day date NOT NULL,
    filename text NOT NULL,
    count bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (day, filename)
);

CREATE INDEX IF NOT EXISTS book_views_filename_idx ON book_views (filename);
