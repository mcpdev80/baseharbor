// Command workload is the application workload of the small existing
// repository fixture used by the BaseHarbor PostgreSQL upgrade-and-restore
// acceptance journey (card 0429-037). BaseHarbor adopts the repository
// without replacing this application code: the workload persists entries
// through the BaseHarbor-injected DATABASE_URL binding of its declared SQL
// instance and serves them over HTTP.
//
// The binary also provides a bounded HTTP client subcommand ("workload http
// METHOD PATH [BODY]") so the acceptance journey can drive the real HTTP API
// from inside the workload container without publishing a host port.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	listenAddress = "0.0.0.0:8080"
	localAddress  = "127.0.0.1:8080"
	maxEntryBytes = 4096
)

type entry struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	CreatedAt string `json:"created_at"`
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "http" {
		if err := clientSubcommand(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "workload http:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 && args[0] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: workload [serve | http METHOD PATH [BODY]]")
		os.Exit(2)
	}
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, "workload serve:", err)
		os.Exit(1)
	}
}

func serve() error {
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		return errors.New("DATABASE_URL is required; the workload consumes the BaseHarbor-managed SQL binding")
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("parse the BaseHarbor SQL binding: %w", err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		return fmt.Errorf("connect through the BaseHarbor SQL binding: %w", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `CREATE TABLE IF NOT EXISTS entries (
		id text PRIMARY KEY,
		entry_key text NOT NULL,
		entry_value text NOT NULL,
		created_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("ensure the workload schema: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /entries", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		if err := decodeJSON(r, &payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(payload.Key) == "" || strings.TrimSpace(payload.Value) == "" ||
			len(payload.Key) > maxEntryBytes || len(payload.Value) > maxEntryBytes {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key and value must be non-empty and bounded"})
			return
		}
		id, err := newEntryID()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "identifier generation failed"})
			return
		}
		var created string
		err = conn.QueryRow(r.Context(),
			`INSERT INTO entries (id, entry_key, entry_value) VALUES ($1, $2, $3) RETURNING created_at`,
			id, payload.Key, payload.Value).Scan(&created)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "entry persistence failed"})
			return
		}
		writeJSON(w, http.StatusCreated, entry{ID: id, Key: payload.Key, Value: payload.Value, CreatedAt: created})
	})
	mux.HandleFunc("GET /entries/{id}", func(w http.ResponseWriter, r *http.Request) {
		var found entry
		err := conn.QueryRow(r.Context(),
			`SELECT id, entry_key, entry_value, created_at FROM entries WHERE id = $1`,
			r.PathValue("id")).Scan(&found.ID, &found.Key, &found.Value, &found.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "entry read failed"})
			return
		}
		writeJSON(w, http.StatusOK, found)
	})
	server := &http.Server{
		Addr:              listenAddress,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return server.ListenAndServe()
}

// clientSubcommand drives the real HTTP API from inside the workload
// container. It prints the response status line followed by the response
// body so the acceptance journey can assert both.
func clientSubcommand(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: workload http METHOD PATH [BODY]")
	}
	method, path := strings.ToUpper(strings.TrimSpace(args[0])), "/"+strings.TrimPrefix(strings.TrimSpace(args[1]), "/")
	var body io.Reader
	if len(args) > 2 {
		body = strings.NewReader(args[2])
	}
	request, err := http.NewRequestWithContext(context.Background(), method, "http://"+localAddress+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	fmt.Printf("%d\n%s\n", response.StatusCode, strings.TrimRight(string(payload), "\n"))
	return nil
}

func decodeJSON(r *http.Request, target any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	var trailing bytes.Buffer
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("invalid JSON body: trailing content")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func newEntryID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}
