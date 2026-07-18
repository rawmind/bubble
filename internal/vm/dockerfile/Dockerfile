FROM node:24-bookworm-slim
RUN apt-get update && apt-get -y upgrade && apt-get install -y --no-install-recommends \
  git curl ripgrep vim ca-certificates bash unzip netcat-openbsd iproute2 \
  && rm -rf /var/lib/apt/lists/*
RUN curl https://cursor.com/install -fsS | bash
RUN npm install -g @anthropic-ai/claude-code
ENV BUBBLE_DIR="/bubble"
ENV PATH="/root/.cursor/bin:/root/.local/bin:$PATH"
RUN command -v cursor-agent && cursor-agent --version
RUN command -v claude && claude --version
RUN git config --global --add safe.directory $BUBBLE_DIR
WORKDIR $BUBBLE_DIR
