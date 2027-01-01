# Host Tidings

Native services listen on `127.0.0.1:8085` and keep data in `/var/lib/tidings`.
The data directory is private (0700) and only one server can use it at a time.
Never serve it from your reverse proxy.

## Authenticator sign-in

Set `TIDINGS_TOTP_KEY` to a unique 32-byte key encoded as hex. You can
generate one with `openssl rand -hex 32`. Put it in the service's private
environment configuration, or in the private environment file used by
Docker Compose, then restart the app.

Members can then open **Two-factor sign-in** from their account page. Add the
setup key to an authenticator and enter a current code to confirm. Save the
single-use recovery codes somewhere safe. After enrollment, both password and
community sign-in ask for an authenticator or recovery code.

Keep the original instance key with your server's private configuration
backups. A restored database with enrolled accounts requires the same key.

## Public address and proxy

Set the public HTTPS address before you invite anyone:

```sh
TIDINGS_BASE_URL="https://tidings.example.org"
TIDINGS_TRUSTED_PROXIES="127.0.0.1/32,::1/128"
```

Trust only proxies you control. Example Caddy, nginx and Apache configurations
are under `deploy/`, and `tidings proxy-config caddy --domain YOUR_DOMAIN`
prints one for your domain. Terminate TLS at the proxy and keep the Tidings
listener private. Containers listen on port 8080 inside the container.

Reading tokens and Overlook connections need a secure connection. When the
proxy reaches Tidings from an address other than loopback, Tidings accepts them
only if that address is in `TIDINGS_TRUSTED_PROXIES` and the proxy sets
`X-Forwarded-Proto` to `https`, replacing any value the visitor sent. The
example configurations do this.

## Plain HTTP on a home network

If you only use Tidings at home and have no HTTPS, `TIDINGS_HOME_HTTP=true` lets it
connect to Overlook over plain HTTP at a private IP address, such as
`http://192.168.1.20:8085`. Set `OVERLOOK_HOME_HTTP=true` on Overlook too.

Nothing sent this way is encrypted: other devices on your network could read
passwords and keys. Leave it off if you don't trust every device on the
network, or if Tidings can be reached from the internet.

To use a name, or an address outside the private ranges, list it instead of
`true`: `TIDINGS_HOME_HTTP="nas.local,100.64.0.0/10"`. Private addresses still
work. A name keeps working when your router gives the machine another number.

Tidings normally refuses to listen beyond this machine without HTTPS. With this
setting it may, once you set its address:

```sh
TIDINGS_ADDR="0.0.0.0:8085"
TIDINGS_BASE_URL="http://192.168.1.20:8085"
TIDINGS_HOME_HTTP="true"
```

## Configuration files

systemd reads `/etc/tidings/tidings.env`; OpenRC reads `/etc/conf.d/tidings`.
Edit the one for your service manager and restart the service. Quote every
value, including numbers and booleans:

```sh
TIDINGS_BASE_URL="https://tidings.example.org"
TIDINGS_BACKUP_KEEP="7"
```

Upgrades keep your local settings. The
[shared configuration convention](https://github.com/airencracken/comfylib/blob/master/docs/configuration.md)
covers quoting and escaping.

## Service account and commands

Debian and Gentoo packages install `/usr/bin/tidings`; the source service
examples use `/usr/local/bin/tidings`. For a source install, create a `tidings`
user and group and the private state directory first.

Run account, backup and restore commands as the account that owns the database.
Installed commands run with `sudo` switch to the service account themselves.
For a portable install, run them as your own unprivileged user with
`TIDINGS_DATA_DIR` set.

```sh
tidings create-owner --username owner
tidings set-password --username member
tidings backup --destination /var/lib/tidings/manual-backups
```

Commands prompt twice for a password with echo off. For automation, use
`--password-file` with a private file the service account can read. Never put a
password on the command line.

## Web search

Members can look for sources on the web by interest once you set up SearXNG,
Brave Search or Kagi. Go to **Admin → Web search**, enter SearXNG's address or
paste a key, and choose **Test and save**. Tidings runs one search and keeps the
service only if it works. No restart is needed.

- For SearXNG, include `json` under `search.formats` in its settings and restart
  it. [SearXNG API](https://docs.searxng.org/dev/search_api.html)
- A key is kept in Tidings' database, so its backups hold the key too. It is
  never shown again.

You can also use the server's configuration. It comes before what Admin saved,
and Admin can't change it.

On Gentoo with OpenRC, use `/etc/conf.d/tidings` and restart with
`rc-service tidings restart`. For systemd, use `/etc/tidings/tidings.env` and
restart with `systemctl restart tidings`. Configure any of these options:

- Set `TIDINGS_SEARXNG_URL="http://127.0.0.1:8080/search"` for a SearXNG instance
  on the same host. Substitute an endpoint reachable from the Tidings service
  or container. In SearXNG, include `json` under `search.formats` and restart
  SearXNG. [SearXNG API](https://docs.searxng.org/dev/search_api.html)
- Set `TIDINGS_SEARXNG_ENGINES="google,bing,duckduckgo"` to offer those engines
  separately alongside the default SearXNG choice. Each name must exist on your
  SearXNG instance. This also works with other engine names such as `startpage`.
  [SearXNG engines](https://docs.searxng.org/user/configured_engines.html)
- Set `TIDINGS_BRAVE_API_KEY` for the Brave Web Search API or
  `TIDINGS_KAGI_API_KEY` for the Kagi v1 Search API. Keep API keys in the private
  service configuration. [Brave API](https://api-dashboard.search.brave.com/documentation/services/web-search),
  [Kagi API](https://help.kagi.com/kagi/api/search.html)

After the restart, go to **Admin → Web search** and test each one. Readers choose one under **Sources → Find feeds by interest**.
Search terms are sent when a reader submits the form. Saving interests and
browsing the built-in directory work with an empty provider configuration.

## Logs and shutdown

systemd logs to the journal (`journalctl -u tidings`). OpenRC logs to
`/var/log/tidings.log`, and the included logrotate rule keeps eight weekly
logs. Logs and backups can contain private data.

SIGTERM stops new requests, waits for background work and closes the database.
Use `/healthz` to check readiness.

See [backups and recovery](automatic-backups.md) and [installation and upgrades](releases.md).

## SSH dashboard

You can run a separate, optional SSH listener in the same service.
See the [SSH setup guide](ssh.md).
