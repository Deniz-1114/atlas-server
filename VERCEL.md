# Deploy Atlas Server to Vercel with its Dockerfile

This repository is configured for Vercel's container framework. With the repository root selected, Vercel builds the root `Dockerfile` and routes incoming HTTP requests to the container, so the web UI, `/api/*`, stream routes, playlists, and health endpoint are served by the existing Go server.

## Deploy

1. Import this repository into a Vercel project and keep the project root at the repository root.
2. Select the repository root as the project root. The checked-in `vercel.json` selects the `container` framework; Vercel uses the root `Dockerfile` as the container build.
3. Add any required secrets as Vercel environment variables; do not commit them to this repository. Set `ATLAS_DATA_DIR=/tmp/atlas-data` for ephemeral writable scratch.
4. Deploy. The app binds to `0.0.0.0` and reads `PORT`; the Dockerfile defaults to `8085` and declares `EXPOSE 8085`. Keep the Vercel container's routed port and `PORT` aligned. If Vercel supplies a runtime `PORT`, the app honors it; otherwise use `8085` or change both the image's `EXPOSE` and its `PORT` default.

`/tmp/atlas-data` prevents the app from relying on files baked into the image, but **it is not durable storage**: a replacement, redeploy, or another instance can have an empty directory. Do not use this path for data you need to keep.

## Persistence limitation

Atlas currently stores durable application state as local files and SQLite (library and watchlist data, media metadata, radio settings, YouTube data, Movie of the Night settings/cache, EPG data, and optional multi-user sessions). `ATLAS_DATA_DIR` and `DB_PATH` currently accept filesystem paths; the app does not yet have a Vercel Blob, object-storage, or remote-database persistence adapter. Vercel's container filesystem must therefore be treated as ephemeral. Backups downloaded from the Admin Dashboard are a manual export, not automatic persistence.

For production data that must survive deployments or be shared between instances, use an external persistence adapter/database and update the relevant file-backed stores before relying on this deployment for writes. Until that work is done, treat the Vercel deployment as disposable/read-only and avoid enabling multi-user mode or storing unique library/settings data there.

## Local Docker check

```sh
docker build -t atlas-server .
docker run --rm -p 8085:8085 \
  -e PORT=8085 \
  -e ATLAS_DATA_DIR=/tmp/atlas-data \
  atlas-server
```

Then check `http://localhost:8085/health`. If you change the container port, update the Dockerfile's `EXPOSE`/default `PORT` and the Vercel service's routed port together.
