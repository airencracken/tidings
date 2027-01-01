# Run Tidings with Docker Compose

Images are published to [GHCR](https://github.com/airencracken/tidings/pkgs/container/tidings)
as `ghcr.io/airencracken/tidings:v0.38.0`, for linux/amd64 and linux/arm64.
There is no `latest` tag, and release tags never change.

Download `docker-compose.yml` from the matching source release. Put your public
address in a private `.env` file next to it:

```sh
TIDINGS_BASE_URL="https://tidings.example.org"
```

Create the owner and start the service:

```sh
docker compose pull
docker compose run --rm tidings create-owner --username owner
docker compose up -d
```

The example publishes `127.0.0.1:8085` to container port 8080; put your HTTPS
reverse proxy in front. The container runs as UID and GID 10001 with a read-only
root filesystem and a private named `/data` volume. If you bind-mount a
directory instead, make it private and owned by 10001:10001. Do not run the
container as root.

A proxy on the host reaches the container from the Docker network's gateway
address, not from loopback. Set `TIDINGS_TRUSTED_PROXIES` to that address, such
as `172.18.0.1`, so reading tokens and Overlook connections work. To find it,
run `docker network inspect tidings_default` (Compose names the network after
your project folder) and look for `Gateway`.

To upgrade, change the image version in `docker-compose.yml`, then run
`docker compose pull` and `docker compose up -d`. Tidings
[backs up its database](automatic-backups.md#before-an-upgrade) before changing
it; keep a copy on another machine too. Named volumes survive
`docker compose down`; `docker compose down --volumes` deletes them.

See the [hosting guide](deployment.md) for settings and
[backups and recovery](automatic-backups.md) for restores.

To build from source instead, run
`docker compose -f docker-compose.yml -f docker-compose.build.yml up --build`.
