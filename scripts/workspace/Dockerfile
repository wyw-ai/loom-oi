FROM debian:12-slim
COPY oic /usr/local/bin/oic
COPY apps /opt/oi/apps
COPY start.sh /opt/oi/start.sh
COPY oic.yaml /etc/loom-oic.yaml
RUN chmod -R a+rX /opt/oi && chmod 0644 /etc/loom-oic.yaml \
    && chmod 0755 /usr/local/bin/oic /opt/oi/start.sh /opt/oi/apps/*/runtime/oiapp-* \
    && mkdir -p /workspace /var/lib/loom-oic /home/agent \
    && chown 1000:1000 /workspace /var/lib/loom-oic /home/agent
ENV HOME=/home/agent
USER 1000:1000
WORKDIR /workspace
ENTRYPOINT ["/opt/oi/start.sh"]
