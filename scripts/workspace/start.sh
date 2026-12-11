#!/bin/sh
set -eu
# The embedded manager reconciles the saved set. Loading a second set of
# legacy instances would recreate a stopped project and publish it twice.
exec /usr/local/bin/oic --config /etc/loom-oic.yaml start --foreground
