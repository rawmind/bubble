FROM node:24-trixie
RUN apt-get update && apt-get install -y \
  git curl ripgrep vim ca-certificates bash unzip netcat-openbsd iproute2 \
  && rm -rf /var/lib/apt/lists/*
RUN curl https://cursor.com/install -fsS | bash
ENV PATH="/root/.cursor/bin:/root/.local/bin:$PATH"
RUN command -v cursor-agent && cursor-agent --version
RUN git config --global --add safe.directory /workspace
WORKDIR /workspace
