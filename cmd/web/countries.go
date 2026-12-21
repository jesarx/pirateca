package main

import (
	"net"
	"net/http"
	"strings"
)

// clientIP obtiene la IP real del visitante.
//
// El servicio escucha solo en 127.0.0.1 detrás de nginx, que pone
// X-Real-IP con la IP de la conexión TCP ($remote_addr): esa es la única
// de fiar. X-Forwarded-For NO lo es por el principio: nginx AÑADE la IP
// real al final de lo que mande el cliente ($proxy_add_x_forwarded_for),
// así que el primer elemento lo puede inventar cualquiera. Antes se
// tomaba ese primero, y un scraper que mande IPs al azar en esa cabecera
// "visitaba" desde Estados Unidos o China, que tienen la mayor parte de
// las direcciones IPv4 del mundo.
func clientIP(r *http.Request) string {
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		if ip := net.ParseIP(real); ip != nil {
			return ip.String()
		}
	}
	// Respaldo si el proxy no pone X-Real-IP: el ÚLTIMO elemento de
	// X-Forwarded-For es el que añadió nuestro propio proxy.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(strings.TrimSpace(host)); ip != nil {
		return ip.String()
	}
	return ""
}

// countryFromHeaders lee el país si un proxy de confianza ya lo resolvió
// (Cloudflare manda CF-IPCountry). Solo se usa si se configuró
// explícitamente con -country-header / PIRATECA_COUNTRY_HEADER: sin un
// proxy así delante, esa cabecera la manda (o la inventa) el cliente.
func (app *application) countryFromHeaders(r *http.Request) string {
	h := app.config.countryHeader
	if h == "" {
		return ""
	}
	if v := strings.TrimSpace(r.Header.Get(h)); len(v) == 2 {
		v = strings.ToUpper(v)
		if v != "XX" && v != "T1" { // desconocido / red Tor
			return v
		}
	}
	return ""
}

// torCountry es el pseudo-país de las visitas que llegan por el servicio
// onion: no tienen país que resolver (la IP es la del daemon de Tor) y
// mezclarlas con «Sin identificar» ocultaría cuánta gente nos lee por
// Tor, que es justo lo interesante de saber.
const torCountry = "TOR"

// countryFlag deriva la bandera emoji del código ISO 3166-1 alpha-2
// (cada letra se mapea a su símbolo indicador regional).
func countryFlag(code string) string {
	if code == torCountry {
		return "🧅"
	}
	if len(code) != 2 {
		return "🏳"
	}
	code = strings.ToUpper(code)
	var flag []rune
	for _, c := range code {
		if c < 'A' || c > 'Z' {
			return "🏳"
		}
		flag = append(flag, rune(0x1F1E6+(c-'A')))
	}
	return string(flag)
}

// countryNames traduce el código ISO al nombre en español. La lista
// cubre los países de habla hispana y los de mayor tráfico en la web;
// para el resto se muestra el código.
var countryNames = map[string]string{
	"MX": "México", "ES": "España", "AR": "Argentina", "CO": "Colombia",
	"CL": "Chile", "PE": "Perú", "VE": "Venezuela", "EC": "Ecuador",
	"GT": "Guatemala", "CU": "Cuba", "BO": "Bolivia", "DO": "República Dominicana",
	"HN": "Honduras", "PY": "Paraguay", "SV": "El Salvador", "NI": "Nicaragua",
	"CR": "Costa Rica", "PA": "Panamá", "UY": "Uruguay", "PR": "Puerto Rico",
	"GQ": "Guinea Ecuatorial",
	"US": "Estados Unidos", "CA": "Canadá", "BR": "Brasil",
	"PT": "Portugal", "FR": "Francia", "DE": "Alemania", "IT": "Italia",
	"GB": "Reino Unido", "IE": "Irlanda", "NL": "Países Bajos", "BE": "Bélgica",
	"CH": "Suiza", "AT": "Austria", "SE": "Suecia", "NO": "Noruega",
	"DK": "Dinamarca", "FI": "Finlandia", "PL": "Polonia", "CZ": "Chequia",
	"GR": "Grecia", "RO": "Rumanía", "HU": "Hungría", "RU": "Rusia",
	"UA": "Ucrania", "TR": "Turquía", "IL": "Israel",
	"CN": "China", "JP": "Japón", "KR": "Corea del Sur", "IN": "India",
	"ID": "Indonesia", "PH": "Filipinas", "VN": "Vietnam", "TH": "Tailandia",
	"AU": "Australia", "NZ": "Nueva Zelanda",
	"SG": "Singapur", "HK": "Hong Kong", "TW": "Taiwán", "MY": "Malasia",
	"PK": "Pakistán", "BD": "Bangladés", "SA": "Arabia Saudita", "AE": "Emiratos Árabes Unidos",
	"IR": "Irán", "IQ": "Irak", "LU": "Luxemburgo", "LT": "Lituania", "LV": "Letonia",
	"EE": "Estonia", "BG": "Bulgaria", "RS": "Serbia", "HR": "Croacia", "SK": "Eslovaquia",
	"SI": "Eslovenia", "IS": "Islandia", "MD": "Moldavia", "BY": "Bielorrusia", "KZ": "Kazajistán",
	"MA": "Marruecos", "DZ": "Argelia", "EG": "Egipto", "ZA": "Sudáfrica",
	"NG": "Nigeria", "KE": "Kenia",
	"??":       "Sin identificar",
	torCountry: "Red Tor",
}

func countryName(code string) string {
	if name, ok := countryNames[code]; ok {
		return name
	}
	return code
}
