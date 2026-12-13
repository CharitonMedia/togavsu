#!/bin/sh
# Starts as root, readies the container, then runs the command as "tester" (not root, passwordless
# sudo). Ready means: sshd's privilege separation directory and host keys exist (a tmpfs /run or a
# fresh volume would drop them), tester owns files like the checkout's owner does so the bind-mounted
# repo is writable, and tester is in the group of the mounted Docker socket.
set -eu
mkdir -p /run/sshd
chmod 0755 /run/sshd
ssh-keygen -A >/dev/null
owner=$(stat -c %u .)
if [ "$owner" != 0 ] && [ "$owner" != "$(id -u tester)" ]; then
  usermod -o -u "$owner" tester
  chown -R tester /home/tester
fi
if [ -S /var/run/docker.sock ]; then
  gid=$(stat -c %g /var/run/docker.sock)
  group=$(getent group "$gid" | cut -d: -f1 || true)
  if [ -z "$group" ]; then
    group=hostdocker
    groupadd -o -g "$gid" "$group"
  fi
  usermod -aG "$group" tester
fi
exec runuser -u tester -- env HOME=/home/tester USER=tester "$@"
