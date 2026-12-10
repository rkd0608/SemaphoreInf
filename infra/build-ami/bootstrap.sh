#!/bin/sh
# One fresh host key per disposable VM. No metadata, user-data or IAM role.
set -eu
umask 077
mkdir /var/lib/sema-build-booted
install -d -m 0700 /etc/sema-build/ssh /run/sshd
ssh-keygen -q -t ed25519 -N '' -f /etc/sema-build/ssh/host_key
# Public key read through the exact EC2 instance's authenticated console API.
printf '\nSEMA_BUILD_HOST_KEY=%s\n' "$(cat /etc/sema-build/ssh/host_key.pub)" > /dev/console
nft -f /etc/sema-build/egress.nft
