#!/bin/bash
# Isolated local Linux qualification only. /repo and /proof are read-only;
# /evidence is a disposable output directory. Requires NET_ADMIN, network none.
set -euo pipefail
mkdir /tmp/pg
chown postgres /tmp/pg
gosu postgres initdb -D /tmp/pg -A trust -U sematest --no-locale >/tmp/init.log
gosu postgres pg_ctl -D /tmp/pg -l /tmp/pg.log -o "-k '' -c listen_addresses=127.0.0.1" -w start >/dev/null
trap 'gosu postgres pg_ctl -D /tmp/pg -m fast -w stop >/dev/null' EXIT
cd /repo/pkg/directory/appdir
export SEMA_TEST_PG='postgresql://sematest@127.0.0.1:5432/postgres?sslmode=disable'
export SEMA_TEST_ADMISSION_MODE=function SEMA_ADMISSION_HARNESS=1 SEMA_ADMISSION_BLACKHOLE=1
export SEMA_HARNESS_OUT=/evidence
postgres --version
/proof/appdir.test -test.v -test.timeout=4m -test.run='^TestPgAdmissionBlackholeDuringC2$'
