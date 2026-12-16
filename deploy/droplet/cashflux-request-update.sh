#!/bin/sh
# Run by the deploy hook: ask systemd to start the updater and return at once.
exec /usr/bin/sudo -n /usr/bin/systemctl start --no-block cashflux-autoupdate.service
