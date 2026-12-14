FROM docker.io/valkey/valkey:9.2.0-alpine@sha256:c8e2d17498838af5d91e12eb7c11220b3434a7b7131a333e3af52ad5e0b80882

USER root
RUN chgrp -R 0 /data \
    && chmod -R g=u /data \
    && chmod 2770 /data
USER valkey:0
