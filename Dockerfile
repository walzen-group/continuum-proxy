ARG BASE_IMAGE=proxy-base:local
FROM ${BASE_IMAGE}
ENV CONTINUUM_ROOT=/var/lib/continuum-proxy \
    HOME=/var/lib/continuum-proxy \
    PATH=/usr/local/bin:/run/current-system/sw/bin:/usr/bin:/bin \
    NIX_LD=/run/current-system/sw/lib/continuum-ld.so \
    NIX_LD_LIBRARY_PATH=/run/current-system/sw/lib \
    CONTINUUM_HOOKS=/run/current-system/sw/share/continuum-proxy/hooks \
    SSL_CERT_FILE=/etc/ssl/certs/ca-bundle.crt
RUN ["/sw/bin/bash", "-euc", "mkdir -p /var/lib/continuum-proxy; chmod 700 /var/lib/continuum-proxy; chown 1000:1000 /var/lib/continuum-proxy"]
WORKDIR /var/lib/continuum-proxy
VOLUME /var/lib/continuum-proxy
# The context is the unpacked, tested linux-amd64 archive.
COPY continuum-proxy continuum-proxy-supervisor continuum-sandbox continuum /usr/local/bin/
# The agent sandbox mounts /usr/bin but not the supervisor's directory.
RUN ["/sw/bin/cp", "/usr/local/bin/continuum", "/usr/bin/continuum"]
USER 1000:1000
ENTRYPOINT ["tini", "--", "continuum-proxy-supervisor", "--mode", "proxy", "--root", "/var/lib/continuum-proxy"]
