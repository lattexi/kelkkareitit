package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------- GPX-mallit ----------

type GPX struct {
	XMLName xml.Name `xml:"gpx"`
	Trk     []Track  `xml:"trk"`
	Wpt     []Wpt    `xml:"wpt"`
	Rte     []Route  `xml:"rte"`
}

type Wpt struct {
	Lat  string   `xml:"lat,attr"`
	Lon  string   `xml:"lon,attr"`
	Ele  *float64 `xml:"ele"`
	Name string   `xml:"name"`
}

type Track struct {
	Name string     `xml:"name"`
	Segs []TrackSeg `xml:"trkseg"`
}

type TrackSeg struct {
	Points []TrackPoint `xml:"trkpt"`
}

type TrackPoint struct {
	Lat string   `xml:"lat,attr"`
	Lon string   `xml:"lon,attr"`
	Ele *float64 `xml:"ele"`
}

type Route struct {
	Name   string       `xml:"name"`
	Points []RoutePoint `xml:"rtept"`
}

type RoutePoint struct {
	Lat string   `xml:"lat,attr"`
	Lon string   `xml:"lon,attr"`
	Ele *float64 `xml:"ele"`
}

// ---------- GeoJSON-mallit ----------

type RouteGeoJSON struct {
	Type string  `json:"type"` // "geojson"
	Data Feature `json:"data"` // yksi Feature, ei lista
}

type Feature struct {
	Type       string         `json:"type"` // "Feature"
	Properties map[string]any `json:"properties"`
	Geometry   Geometry       `json:"geometry"`
}

type Geometry struct {
	Type        string `json:"type"` // "LineString"
	Coordinates any    `json:"coordinates"`
}

// ---------- Apufunktiot ----------

func parseFloat(s string) (float64, error) {
	return strconv.ParseFloat(s, 64)
}

// Luo [lon, lat] tai [lon, lat, ele]
func makeCoord(lon, lat string, ele *float64) ([]float64, error) {
	lo, err := parseFloat(lon)
	if err != nil {
		return nil, err
	}
	la, err := parseFloat(lat)
	if err != nil {
		return nil, err
	}

	if ele != nil {
		return []float64{lo, la, *ele}, nil
	}
	return []float64{lo, la}, nil
}

// GPX -> GeoJSON
func gpxToGeoJSON(g GPX) (*RouteGeoJSON, error) {
	var coords [][]float64
	props := map[string]any{}

	if len(g.Trk) > 0 {
		trk := g.Trk[0]
		if len(trk.Segs) == 0 {
			return nil, fmt.Errorf("track (trk) ei sisällä yhtään segmenttiä")
		}

		for _, seg := range trk.Segs {
			for _, p := range seg.Points {
				coord, err := makeCoord(p.Lon, p.Lat, p.Ele)
				if err != nil {
					return nil, fmt.Errorf("virhe reittipisteen koordinaateissa (trk): %w", err)
				}
				coords = append(coords, coord)
			}
		}

		if trk.Name != "" {
			props["name"] = trk.Name
		} else {
			props["name"] = "GPX Track"
		}

	} else {
		return nil, fmt.Errorf("GPX ei sisällä yhtään <trk> reittejä")
	}

	if len(coords) == 0 {
		return nil, fmt.Errorf("reitti ei sisällä yhtään pisteitä")
	}

	feature := Feature{
		Type:       "Feature",
		Properties: props,
		Geometry: Geometry{
			Type:        "LineString",
			Coordinates: coords,
		},
	}

	return &RouteGeoJSON{
		Type: "geojson", // suoraan MapLibre source type
		Data: feature,
	}, nil
}

// ---------- Tallennus tiedostoon ----------

func sanitizeFileName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "route"
	}
	// hyvin yksinkertainen sanitointi
	replacer := strings.NewReplacer(" ", "_", "/", "_", "\\", "_")
	name = replacer.Replace(name)
	return name
}

// palauttaa (polku, id, err)
// id = sanitoitu nimi ilman .json -päätettä (käytetään myöhemmin hakemiseen)
func saveRouteToFile(name string, fc *RouteGeoJSON) (string, string, error) {
	if err := os.MkdirAll("uploads", 0o755); err != nil {
		return "", "", err
	}

	id := sanitizeFileName(name)
	filename := id + ".json"
	path := filepath.Join("uploads", filename)

	if _, err := os.Stat(path); err == nil {
		// Tiedosto on jo olemassa, palautetaan virhe
		return "", "", fmt.Errorf("route with name '%s' already exists", name)
	}

	f, err := os.Create(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(fc); err != nil {
		return "", "", err
	}

	return path, id, nil
}

func deleteRouteFile(id string) error {
	filename := id + ".json"
	path := filepath.Join("uploads", filename)
	return os.Remove(path)
}

// ---------- HTTP-handlerit ----------

// GET /routes/{name} -> palauttaa kyseisen reitin GeoJSONina
func routeHandlerGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		fmt.Fprint(w, "method not allowed")
		return
	}

	rawName := strings.TrimPrefix(r.URL.Path, "/routes/")
	if rawName == "" {
		http.Error(w, "missing route name", http.StatusBadRequest)
		return
	}

	id := sanitizeFileName(rawName)
	filename := id + ".json"
	path := filepath.Join("uploads", filename)

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "route not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to open route file: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()

	var fc RouteGeoJSON
	if err := json.NewDecoder(f).Decode(&fc); err != nil {
		http.Error(w, "failed to parse route file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(fc); err != nil {
		log.Println("encode error:", err)
	}
}

// Palauttaa reitit listana json objekteja:
// [
//
//	{ "name": "<id>", "geojson": { ... } },
//	...
//
// ]
func listRoutes(w http.ResponseWriter) {
	type routeObj struct {
		Name    string        `json:"name"` // id (sanitoitu nimi)
		GeoJSON *RouteGeoJSON `json:"geojson"`
	}

	// Jos uploads-kansiota ei ole, palautetaan tyhjä lista
	if err := os.MkdirAll("uploads", 0o755); err != nil {
		http.Error(w, "failed to access uploads dir: "+err.Error(), http.StatusInternalServerError)
		return
	}

	entries, err := os.ReadDir("uploads")
	if err != nil {
		http.Error(w, "failed to read uploads dir: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var list []routeObj

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}

		path := filepath.Join("uploads", e.Name())
		f, err := os.Open(path)
		if err != nil {
			log.Println("skip route file (open error):", path, err)
			continue
		}

		var fc RouteGeoJSON
		if err := json.NewDecoder(f).Decode(&fc); err != nil {
			log.Println("skip route file (json error):", path, err)
			f.Close()
			continue
		}
		f.Close()

		name := strings.TrimSuffix(e.Name(), ".json") // tämä on id
		list = append(list, routeObj{
			Name:    name,
			GeoJSON: &fc,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(list); err != nil {
		log.Println("encode error:", err)
	}
}

const maxUploadSize = 5 * 1024 * 1024

func uploadRoute(w http.ResponseWriter, r *http.Request) {

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize)

	if err := r.ParseMultipartForm(20 << 20); err != nil {
		http.Error(w, "invalid form: "+err.Error(), http.StatusBadRequest)
		return
	}

	name := r.FormValue("name")
	if strings.TrimSpace(name) == "" {
		http.Error(w, "missing name", http.StatusBadRequest)
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file field 'file': "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	buf := make([]byte, 512)
	n, err := file.Read(buf)
	if err != nil && err != io.EOF {
		http.Error(w, "failed to read file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	contentType := http.DetectContentType(buf[:n])
	if !strings.Contains(contentType, "text") && !strings.Contains(contentType, "xml") {
		http.Error(w, "invalid file type", http.StatusBadRequest)
		return
	}

	data, err := io.ReadAll(io.MultiReader(bytes.NewReader(buf[:n]), file))
	if err != nil {
		http.Error(w, "failed to read file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	var gpx GPX
	if err := xml.Unmarshal(data, &gpx); err != nil {
		http.Error(w, "failed to parse GPX: "+err.Error(), http.StatusBadRequest)
		return
	}

	fc, err := gpxToGeoJSON(gpx)
	if err != nil {
		http.Error(w, "failed to convert to GeoJSON: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Tallennus uploads-kansioon
	filePath, id, err := saveRouteToFile(name, fc)
	if err != nil {
		log.Println("failed to save route file:", err)
		if strings.Contains(err.Error(), "already exists") {
			http.Error(w, "route with this name already exists", http.StatusConflict)
		} else {
			http.Error(w, "failed to save route file: "+err.Error(), http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	resp := map[string]any{
		"name":     name, // alkuperäinen nimi
		"id":       id,   // sanitoitu tunniste, käytä /routes/{id}
		"filePath": filePath,
	}
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		log.Println("encode error:", err)
	}
}

func deleteFileRoute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		fmt.Fprint(w, "method not allowed")
		return
	}

	rawName := strings.TrimPrefix(r.URL.Path, "/routes/")
	if rawName == "" {
		http.Error(w, "missing route name", http.StatusBadRequest)
		return
	}

	id := sanitizeFileName(rawName)

	if err := deleteRouteFile(id); err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "route not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to delete route file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// ---------- middleware ----------
type Middleware func(http.Handler) http.Handler

func Chain(h http.Handler, middlewares ...Middleware) http.Handler {
	for _, m := range middlewares {
		h = m(h)
	}
	h = rateLimitMiddleware(h)
	h = recoveryMiddleware(h)
	return h
}

// ---------- Middlewares ----------
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// rate limiting middleware
var (
	rlMu       sync.Mutex
	rlVisitors = make(map[string]*rateInfo)
)

type rateInfo struct {
	windowStart time.Time
	count       int
}

const (
	rateLimit  = 60          // max 60 per ip
	rateWindow = time.Minute // per minuutti
)

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)

		rlMu.Lock()
		now := time.Now()
		info, ok := rlVisitors[ip]
		if !ok || now.Sub(info.windowStart) > rateWindow {
			info = &rateInfo{
				windowStart: now,
				count:       0,
			}
			rlVisitors[ip] = info
		}

		if info.count >= rateLimit {
			rlMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"too many requests"}`))
			return
		}

		info.count++
		rlMu.Unlock()

		next.ServeHTTP(w, r)
	})
}

func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic recovered: %v\n%s", rec, debug.Stack())
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

// ---------- main ----------

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	mux := http.NewServeMux()

	// /routes
	mux.Handle("/routes", Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				listRoutes(w)
			case http.MethodPost:
				uploadRoute(w, r)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
				fmt.Fprint(w, "method not allowed")
			}
		}),
		corsMiddleware,
	))

	// /routes/{name}
	mux.Handle("/routes/", Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				routeHandlerGet(w, r)
			case http.MethodDelete:
				deleteFileRoute(w, r)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
				fmt.Fprint(w, "method not allowed")
			}
		}),
		corsMiddleware,
	))

	log.Printf("Listening on :%s\n", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
