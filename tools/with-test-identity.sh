#!/bin/sh
# Run a test command with the Auth0 test identity loaded, so nobody types it per run:
#   tools/with-test-identity.sh python3 infra/localstack/stack.py run --workload suite
# Non-secret IDs come from ~/.config/semaphore/auth0.env (mode 0600); the client secret comes
# from the macOS Keychain item "semaphore-auth0-client-secret" straight into the process
# environment, which the runners read once and remove. Nothing is printed.
set -eu
env_file="${SEMA_TEST_IDENTITY_FILE:-$HOME/.config/semaphore/auth0.env}"
[ "$#" -gt 0 ] || { echo "usage: $0 command [args...]" >&2; exit 2; }
[ -f "$env_file" ] || { echo "missing $env_file" >&2; exit 1; }
case "$(stat -f %Lp "$env_file" 2>/dev/null || stat -c %a "$env_file")" in
  600|400) ;;
  *) echo "$env_file must be mode 600" >&2; exit 1 ;;
esac
set -a
# shellcheck disable=SC1090
. "$env_file"
set +a
SEMA_AUTH0_CLIENT_SECRET=$(security find-generic-password -s semaphore-auth0-client-secret -w) ||
  { echo "Keychain item semaphore-auth0-client-secret is missing or access was refused" >&2; exit 1; }
export SEMA_AUTH0_CLIENT_SECRET
exec "$@"
