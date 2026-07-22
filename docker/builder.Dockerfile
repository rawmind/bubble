ARG RUN_USER
ARG BUBBLE_BASE_IMAGE=node:24-alpine3.23
FROM $BUBBLE_BASE_IMAGE
ARG RUN_USER
ENV LANG=C.UTF-8
RUN apk update && apk upgrade && apk add --no-cache \
 git ripgrep bash iproute2 sudo curl ca-certificates vim-tiny unzip \
 && rm -rf /var/cache/apk/*
RUN adduser -D "$RUN_USER" \
  && echo "$RUN_USER ALL=(ALL) NOPASSWD:ALL" > "/etc/sudoers.d/$RUN_USER" \
  && chmod 0440 "/etc/sudoers.d/$RUN_USER"
ENV BUBBLE_DIR="/home/$RUN_USER/bubble"
ENV PATH="/home/$RUN_USER/.cursor/bin:/home/$RUN_USER/.local/bin:$PATH"
USER $RUN_USER
RUN git config --global --add safe.directory $BUBBLE_DIR
RUN git config --global user.email "wanderer@bubble"
RUN git config --global user.name "Bubble Wanderer"
WORKDIR $BUBBLE_DIR
