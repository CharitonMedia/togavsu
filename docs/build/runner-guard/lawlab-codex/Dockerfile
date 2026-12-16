# The LawLab Codex builder runner: the togavsu LawLab runner image plus Codex, installed for all users.
# Codex signs in to Patrick's ChatGPT account with a device code; the sign-in lives in the codex-home volume.
# Codex sits at the standalone release path that LawLab's existing "codex" AppArmor profile covers, so its own
# sandbox (bubblewrap) can start inside this container and keep build commands away from the sign-in.
FROM togavsu-gh-runner:local
USER root
ARG CODEX_VERSION=0.177.4
ARG CODEX_RELEASE=/home/patrick/.codex/packages/standalone/releases/0.177.4-npm
RUN npm install --global --no-fund --no-audit "@openai/codex@${CODEX_VERSION}" \
    && vendor=/usr/local/lib/node_modules/@openai/codex/node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl \
    && install -d -m 755 "$(dirname "$CODEX_RELEASE")" \
    && cp -a "$vendor" "$CODEX_RELEASE" \
    && chown -R root:root /home/patrick && chmod -R a+rX,go-w /home/patrick \
    && test -x "$CODEX_RELEASE/bin/codex" && test -x "$CODEX_RELEASE/codex-resources/bwrap" \
    && npm uninstall --global @openai/codex \
    && ln -sf "$CODEX_RELEASE/bin/codex" /usr/local/bin/codex && codex --version
COPY entrypoint.sh /usr/local/bin/togavsu-codex-runner-entrypoint
COPY job-started.sh /usr/local/bin/togavsu-codex-job-started.sh
RUN chown root:root /usr/local/bin/togavsu-codex-runner-entrypoint /usr/local/bin/togavsu-codex-job-started.sh \
    && chmod 755 /usr/local/bin/togavsu-codex-runner-entrypoint /usr/local/bin/togavsu-codex-job-started.sh \
    && install -d -o runner -g runner -m 700 /codex-home
ENV CODEX_HOME=/codex-home
USER runner
ENTRYPOINT ["/usr/local/bin/togavsu-codex-runner-entrypoint"]
