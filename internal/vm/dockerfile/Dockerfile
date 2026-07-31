ARG RUN_USER
ARG BUBBLE_BASE_IMAGE=node:24-bookworm-slim@sha256:6f7b03f7c2c8e2e784dcf9295400527b9b1270fd37b7e9a7285cf83b6951452d
FROM $BUBBLE_BASE_IMAGE
ARG RUN_USER
ENV LANG=C.UTF-8
RUN apt-get update && apt-get -y upgrade && apt-get install -y --no-install-recommends \
  git curl ripgrep vim-tiny ca-certificates bash unzip iproute2 sudo \
  && rm -rf /var/lib/apt/lists/*
RUN useradd -m -s /bin/bash "$RUN_USER" \
  && echo "$RUN_USER ALL=(ALL) NOPASSWD:ALL" > "/etc/sudoers.d/$RUN_USER" \
  && chmod 0440 "/etc/sudoers.d/$RUN_USER" \
  && chown -R "$RUN_USER":"$RUN_USER" "$(npm config get prefix)/lib/node_modules" "$(npm config get prefix)/bin" "$(npm config get prefix)/share" 2>/dev/null
USER $RUN_USER
RUN echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
ENV PATH="/home/$RUN_USER/.local/bin:$PATH"
RUN curl -fsS https://cursor.com/install -o /tmp/cursor-install.sh \
  && bash /tmp/cursor-install.sh \
  && rm -f /tmp/cursor-install.sh
RUN npm install -g @anthropic-ai/claude-code
ENV BUBBLE_DIR="/home/$RUN_USER/bubble"
RUN command -v claude && claude --version
RUN command -v cursor-agent && cursor-agent --version
RUN git config --global --add safe.directory $BUBBLE_DIR
RUN git config --global user.email "wanderer@bubble"
RUN git config --global user.name "Bubble Wanderer"
WORKDIR $BUBBLE_DIR
