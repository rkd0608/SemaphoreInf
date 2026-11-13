#!/bin/sh
set -eu
project=$(CDPATH= cd "$(dirname "$0")" && pwd)
exec sema-app app test --spec "$project/app.json" --fixture "$project/fixture.json" "$@"
