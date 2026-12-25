#!/usr/bin/env bash
# Writes deploy/.env with freshly generated secrets for the compose stack.
# It never overwrites an existing file and never prints the password.
#
# Usage: bash deploy/init-env.sh
set -euo pipefail
umask 077

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
env_file="$here/.env"

if [[ -e "$env_file" ]]; then
  echo "deploy/.env already exists; not overwriting"
  exit 0
fi

# /dev/urandom and base64 rather than openssl, so a minimal host works. The
# master key is standard base64 of 32 bytes, as secrets.ParseMasterKey requires;
# the password is 24 URL-safe characters.
master_key="$(head -c 32 /dev/urandom | base64)"
admin_password="$(head -c 18 /dev/urandom | base64 | tr '+/' '-_')"

tmp="$(mktemp "$here/.env.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
{
  echo "GW_MASTER_KEY=$master_key"
  echo "GW_ADMIN_EMAIL=admin@zapway.local"
  echo "GW_ADMIN_PASSWORD=$admin_password"
  echo "ZW_OLLAMA_MODEL=llama3.2:1b"
} >"$tmp"
chmod 600 "$tmp"
# A hard link fails if the file appeared meanwhile, so a race cannot overwrite it.
ln "$tmp" "$env_file"

echo "wrote deploy/.env (mode 600)"
echo "  admin email:    admin@zapway.local"
echo "  admin password: in deploy/.env (GW_ADMIN_PASSWORD); it is not printed here"
echo
echo "Back up GW_MASTER_KEY from deploy/.env. Provider credentials are encrypted"
echo "with it: if it is lost they become unreadable and the gateway refuses to start."
