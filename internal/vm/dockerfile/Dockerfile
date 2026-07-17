FROM node:24-trixie
RUN apt-get update && apt-get install -y \
  git curl ripgrep vim ca-certificates bash unzip netcat-openbsd imagemagick=8:7.* libheif1 libjpeg-turbo-progs libgomp1 webp iproute2 \
  && rm -rf /var/lib/apt/lists/*
RUN curl https://cursor.com/install -fsS | bash
RUN apt-get update && \
    apt-get install -y curl gnupg && \
    curl -fsSL https://pgp.mongodb.com/server-8.0.asc | \
      gpg --dearmor -o /usr/share/keyrings/mongodb-server-8.0.gpg && \
    echo "deb [ signed-by=/usr/share/keyrings/mongodb-server-8.0.gpg ] https://repo.mongodb.org/apt/debian bookworm/mongodb-org/8.0 main" \
      > /etc/apt/sources.list.d/mongodb-org-8.0.list && \
    apt-get update && \
    apt-get install -y mongodb-mongosh
ENV PATH="/root/.cursor/bin:/root/.local/bin:$PATH"
RUN command -v cursor-agent && cursor-agent --version
RUN git config --global --add safe.directory /workspace
WORKDIR /workspace
