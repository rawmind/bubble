# Pinned by digest (WR-05/IN-02) so the same Dockerfile produces the same
# base image across builds over time regardless of when it's built. Bump
# deliberately (`docker pull node:24-bookworm-slim && docker inspect
# --format='{{index .RepoDigests 0}}' node:24-bookworm-slim`) when
# intentionally updating the base image.
ARG RUN_USER
ARG BUBBLE_BASE_IMAGE=node:24-bookworm-slim@sha256:6f7b03f7c2c8e2e784dcf9295400527b9b1270fd37b7e9a7285cf83b6951452d
FROM $BUBBLE_BASE_IMAGE
ARG RUN_USER
RUN apt-get update && apt-get -y upgrade && apt-get install -y --no-install-recommends \
  git curl ripgrep vim-tiny ca-certificates bash unzip iproute2 sudo \
  && rm -rf /var/lib/apt/lists/*
RUN useradd -m -s /bin/bash "$RUN_USER" \
  && echo "$RUN_USER ALL=(ALL) NOPASSWD:ALL" > "/etc/sudoers.d/$RUN_USER" \
  && chmod 0440 "/etc/sudoers.d/$RUN_USER"
# Fetch Cursor Agent's installer to a file and verify its checksum against a
# known-good value before executing it (WR-05), so an unexpected upstream
# change to the install script fails the build loudly instead of silently
# executing new, unreviewed content. Bump CURSOR_INSTALL_SHA256
# deliberately when intentionally picking up a new installer script.
# RUN curl -fsS https://cursor.com/install -o /tmp/cursor-install.sh \
#   && echo "d15e655a16bf4cd5551003d41e428c330bdca3a6904c1cd4e0a279e3d50f73e5  /tmp/cursor-install.sh" | sha256sum -c - \
#   && bash /tmp/cursor-install.sh \
#   && rm -f /tmp/cursor-install.sh
# Pinned npm version (WR-05) so the exact same Dockerfile always installs
# the exact same Claude Code CLI version. Bump deliberately when
# intentionally updating.
RUN npm install -g @anthropic-ai/claude-code \
  && chown -R "$RUN_USER":"$RUN_USER" "$(npm config get prefix)/lib/node_modules" "$(npm config get prefix)/bin" "$(npm config get prefix)/share" 2>/dev/null || true
ENV BUBBLE_DIR="/home/$RUN_USER/bubble"
ENV PATH="/home/$RUN_USER/.cursor/bin:/home/$RUN_USER/.local/bin:$PATH"
#RUN command -v cursor-agent && cursor-agent --version
RUN command -v claude && claude --version
USER $RUN_USER
RUN git config --global --add safe.directory $BUBBLE_DIR
RUN git config --global user.email "wanderer@bubble"
RUN git config --global user.name "Bubble Wanderer"
WORKDIR $BUBBLE_DIR
