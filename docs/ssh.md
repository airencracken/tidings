# Read Tidings over SSH

Use `man tidings` or `info tidings` for local setup examples. Gentoo builds
include the SSH listener when the `ssh` USE flag is enabled.

Enable the Wish listener in your service configuration.

```ini
TIDINGS_SSH_ADDR="127.0.0.1:2223"
TIDINGS_SSH_KEYS_FILE="/var/lib/tidings/ssh-keys"
```

Use a private key roster readable by the service account. Each line starts
with an exact existing Tidings username and then the contents of that
member's OpenSSH public key file.

```text
alice ssh-ed25519 PUBLIC_KEY_DATA laptop
```

Replace `PUBLIC_KEY_DATA` with the copied data from the member's `.pub` file.
Use mode 0600 for a service-owned roster or 0640 for a roster readable by
the service group. You can enroll multiple keys for the same account.
Changes to the roster apply to new connections and to active readers on
their next refresh or authorization check.

The SSH address above accepts loopback connections. To connect remotely,
bind to an appropriate interface and allow its TCP port in the firewall.
The persistent host key defaults to `ssh-host-ed25519` in the service data
directory. To supply another private host key, set `TIDINGS_SSH_HOST_KEY`.

```sh
ssh -t -p 2223 alice@tidings.example.org
```

For a plain list of the first page of unread headlines and sources, run
`ssh -T -p 2223 alice@tidings.example.org`. It leaves reading state alone.
You can pipe the result to `less` or a script.

Home and End select the first or last row on this page. In a story they
jump to the top and bottom. Space advances a screen and Backspace goes
back a screen. A percentage in the footer tracks your progress.

Tab and Shift+Tab switch between Unread, Saved, All stories, Interest matches, and From your people. From your people lists stories other members sent you, with the sender and note; opening one there counts as opening it in the browser. Use j/k or Up/Down to move, Enter or Right to read a story, and Esc or Left to go back. Page Up and Page Down move between result pages or scroll an open story. Use m to toggle read, s to toggle saved, and x to toggle skipped. These update the same reading state you see in the browser. Interest matches also uses stories you open over SSH. Muted topics set in the browser apply to the SSH shelves. The terminal reads the feed or full-story copy already stored on the server. Stories with a podcast episode end with the episode address and, when the feed gives it, its length; the terminal does not play audio.
Press r to refresh and q to quit.
