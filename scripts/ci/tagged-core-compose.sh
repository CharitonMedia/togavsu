# Include these service overrides under services: for a tagged source check.
tagged_core_compose_services() {
  image=${TOGAVSU_EDITOR_BASE_IMAGE:?missing tagged core image}
  actual=$("$1" image inspect --format '{{.Id}}' "$image") || return 1
  if [ "$actual" != "${TOGAVSU_EDITOR_BASE_IMAGE_ID:?missing tagged core image ID}" ]; then
    echo "The Compose core image does not match the tagged acceptance build" >&2
    return 1
  fi
  cat <<EOF
  core:
    image: $image
    build: !reset null
    pull_policy: never
  migrate:
    image: $image
    build: !reset null
    pull_policy: never
EOF
}

verify_tagged_core_container() {
  running_id=$("$1" inspect --format '{{.Image}}' "$2") || return 1
  if [ "$running_id" != "${TOGAVSU_EDITOR_BASE_IMAGE_ID:?missing tagged core image ID}" ]; then
    echo "The running Compose core does not match the tagged acceptance build" >&2
    return 1
  fi
}
