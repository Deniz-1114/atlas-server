# Persistent application data

Atlas stores the local YouTube profiles, subscriptions, watch history, and Watch later list in `youtube-library.json` beside `library.json`. Configure a persistent data directory so those files survive container replacement or redeployment:

```sh
ATLAS_DATA_DIR=/data
```

The same directory is used for the library, watchlist, and (unless `DB_PATH` is set) the multi-user SQLite database. The directory must be backed by persistent storage, such as a Docker bind mount or named volume:

```sh
docker run -p 8085:8085 -e ATLAS_DATA_DIR=/data -v atlas-data:/data your-atlas-image
```

The equivalent command-line option is `--data-dir /data`. A server restart preserves data on a persistent filesystem; an ephemeral container filesystem cannot preserve it across container replacement or redeployment.
