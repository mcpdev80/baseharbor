FROM docker.io/valkey/valkey:9.2.1-alpine@sha256:89a978dab433c98ba6dfcd06cb94a8adb57ccc465306d35e4e03bd3ce5083b66

USER root
RUN chgrp -R 0 /data \
    && chmod -R g=u /data \
    && chmod 2770 /data
USER valkey:0
