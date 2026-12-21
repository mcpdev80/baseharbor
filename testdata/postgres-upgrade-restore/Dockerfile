# The acceptance journey (and manual reproduction) pre-builds the workload
# binary from this repository's module context and places it at workload-bin
# before apply, keeping the container build free of external network access.
# See README.md for the exact commands.
FROM alpine:3.22
COPY workload-bin /usr/local/bin/workload
ENTRYPOINT ["/usr/local/bin/workload", "serve"]