# Persistent application data

Atlas stores the local YouTube profiles, subscriptions, watch history, and Watch later list in `youtube-library.json` beside `library.json`. The Movie of the Night API key entered in the web UI is stored server-side in `movieofthenight_api_key.json` beside the configured `library.json` (under `ATLAS_DATA_DIR` by default), with owner-only file permissions; its value is never returned to the browser after saving. Movie of the Night service lists, paginated catalogue pages, and weekly change-sync cursors are persisted in the adjacent `movieofthenight_catalog/` directory. Service searches request the `service.subscription` catalog, excluding free, rental, purchase, and add-on availability, except Tabii which includes both its subscription and free catalogs and returns movies plus series. Movie of the Night requests Turkish localized titles with `output_language=tr`; TMDB-backed catalogs request `language=tr-TR` and prefer the Turkish title, falling back to the original only when no Turkish title exists. Titles explicitly tagged with a Kids/Children genre are omitted; a Family or Animation genre alone is not treated as a kids tag. The Tabii search additionally filters `show_original_language=tr`; other services have no original-language restriction. When the catalogue is used, Atlas checks the country-wide Movie of the Night change feed once per week for new, updated, and removed movies; changed search pages are invalidated and fetched lazily as users browse. Individual pages are also refreshed on demand after seven days. Atlas does not crawl every service or page automatically. Configure a persistent data directory so these settings survive container replacement or redeployment:

```sh
ATLAS_DATA_DIR=/data
```

The same directory is used for the library, watchlist, and (unless `DB_PATH` is set) the multi-user SQLite database. The directory must be backed by persistent storage, such as a Docker bind mount or named volume:

```sh
docker run -p 8085:8085 -e ATLAS_DATA_DIR=/data -v atlas-data:/data your-atlas-image
```

The equivalent command-line option is `--data-dir /data`. A server restart preserves data on a persistent filesystem; an ephemeral container filesystem cannot preserve it across container replacement or redeployment.
