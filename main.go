package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

// Ghost is one player's last known position, tagged with the Roblox server it came from.
type Ghost struct {
	UserID    int64   `json:"userId"`
	ServerID  string  `json:"serverId"`
	RoomID    string  `json:"roomId"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Z         float64 `json:"z"`
	RY        float64 `json:"ry"`
	Anim      string  `json:"anim"`
	UpdatedAt int64   `json:"updatedAt"` // was "-", so Lua never received it
}

type syncRequest struct {
	ServerID string  `json:"serverId"`
	RoomID   string  `json:"roomId"`
	Players  []Ghost `json:"players"`
}

const (
	staleAfter   = 5 * time.Second  // ghosts older than this aren't sent to clients
	deleteAfter  = 20 * time.Second // ghosts older than this are removed from memory
	maxPerServer = 100              // sanity cap on players per Roblox server
)

var (
	mu     sync.RWMutex
	ghosts = map[string]Ghost{} // key: serverId + ":" + userId
	apiKey = os.Getenv("API_KEY")
)

func key(serverID string, userID int64) string {
	return serverID + ":" + strconv.FormatInt(userID, 10)
}

func authorized(r *http.Request) bool {
	if apiKey == "" {
		return true // no key configured (fine for local testing only)
	}
	return r.Header.Get("X-API-Key") == apiKey
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func store(g Ghost) {
	g.UpdatedAt = time.Now().UnixMilli()
	mu.Lock()
	ghosts[key(g.ServerID, g.UserID)] = g
	mu.Unlock()
}

// othersThan returns fresh ghosts that did NOT come from serverID.
func othersThan(serverID string) []Ghost {
	cutoff := time.Now().Add(-staleAfter).UnixMilli()
	out := []Ghost{}
	mu.RLock()
	for _, g := range ghosts {
		if g.ServerID != serverID && g.UpdatedAt >= cutoff {
			out = append(out, g)
		}
	}
	mu.RUnlock()
	return out
}

// GET /update?server=JOBID&user=123&x=1&y=2&z=3&ry=90&anim=walk
// Stores one player's position.
func handleUpdate(w http.ResponseWriter, r *http.Request) {
	if !authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	q := r.URL.Query()
	serverID := q.Get("server")
	userID, err1 := strconv.ParseInt(q.Get("user"), 10, 64)
	x, err2 := strconv.ParseFloat(q.Get("x"), 64)
	y, err3 := strconv.ParseFloat(q.Get("y"), 64)
	z, err4 := strconv.ParseFloat(q.Get("z"), 64)
	ry, _ := strconv.ParseFloat(q.Get("ry"), 64)
	if serverID == "" || err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "need server, user, x, y, z"})
		return
	}
	store(Ghost{UserID: userID, ServerID: serverID, X: x, Y: y, Z: z, RY: ry, Anim: q.Get("anim")})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// GET /ghosts?server=JOBID
// Returns every recent player that is NOT in the given server.
func handleGhosts(w http.ResponseWriter, r *http.Request) {
	if !authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	serverID := r.URL.Query().Get("server")
	if serverID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "need server"})
		return
	}
	writeJSON(w, http.StatusOK, othersThan(serverID))
}

// POST /sync   body: {"serverId":"...","players":[{"userId":1,"x":0,"y":5,"z":0,"ry":0,"anim":"idle"}]}
// Uploads ALL players of one server and returns the ghosts from other servers in a single request.
// Recommended: Roblox limits HttpService to ~500 requests/min per server.
func handleSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	if !authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req syncRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ServerID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
		return
	}
	if len(req.Players) > maxPerServer {
		req.Players = req.Players[:maxPerServer]
	}
	for _, p := range req.Players {
		p.ServerID = req.ServerID
		p.RoomID = req.RoomID
		store(p)
	}
	writeJSON(w, http.StatusOK, othersThan(req.ServerID))
}

func cleanupLoop() {
	for range time.Tick(10 * time.Second) {
		cutoff := time.Now().Add(-deleteAfter).UnixMilli()
		mu.Lock()
		for k, g := range ghosts {
			if g.UpdatedAt < cutoff {
				delete(ghosts, k)
			}
		}
		mu.Unlock()
	}
}

func main() {
	go cleanupLoop()

	mux := http.NewServeMux()
	mux.HandleFunc("/update", handleUpdate)
	mux.HandleFunc("/ghosts", handleGhosts)
	mux.HandleFunc("/sync", handleSync)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	port := os.Getenv("PORT") // Render sets this
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      mux,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
	log.Println("ghost server listening on :" + port)
	log.Fatal(srv.ListenAndServe())
}
