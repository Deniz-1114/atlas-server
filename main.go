package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"anthology-dav/config"
	"anthology-dav/server"
)

func main() {
	cfg := config.Get()
	hostFlag := flag.String("host", config.DefaultHost, "Bind host address")
	defaultPort := config.DefaultPort
	if envPort := os.Getenv("PORT"); envPort != "" {
		if p, err := strconv.Atoi(envPort); err == nil && p > 0 {
			defaultPort = p
		}
	}
	portFlag := flag.Int("port", defaultPort, "Bind port number")
	watchlistFlag := flag.String("watchlist", "", "Path to watchlist.json file")
	libraryFlag := flag.String("library", "", "Path to library.json file")
	publicURLFlag := flag.String("public-url", os.Getenv("ANTHOLOGY_PUBLIC_URL"), "Client-facing base URL written into .strm files (e.g. http://debian:8085)")
	multiUserFlag := flag.Bool("multi-user", cfg.MultiUser, "Enable multi-user authentication mode with SQLite")
	dbPathFlag := flag.String("db", os.Getenv("DB_PATH"), "Path to SQLite database file")
	dataDirFlag := flag.String("data-dir", os.Getenv("ATLAS_DATA_DIR"), "Persistent directory for library, YouTube subscriptions/history, watchlist, database, and caches")
	flag.Parse()

	inst, err := server.Start(server.Options{
		Host:          *hostFlag,
		Port:          *portFlag,
		DataDir:       *dataDirFlag,
		WatchlistPath: *watchlistFlag,
		LibraryPath:   *libraryFlag,
		PublicURL:     *publicURLFlag,
		MultiUser:     *multiUserFlag,
		DBPath:        *dbPathFlag,
	})
	if err != nil {
		log.Fatalf("[FATAL] Failed to start anthology-dav: %v", err)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	log.Printf("[INFO] Shutting down anthology-dav...")
	if err := inst.Stop(); err != nil {
		log.Printf("[WARN] Graceful shutdown error: %v", err)
	}
	log.Printf("[INFO] Server stopped cleanly.")
}
