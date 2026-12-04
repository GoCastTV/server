#!/bin/sh
set -eu
umask 077
: "${DATA_DIR:=/data}"
export DATA_DIR
/usr/local/bin/certgen -data-dir "$DATA_DIR"
exec /usr/local/bin/gocast-tv "$@"
