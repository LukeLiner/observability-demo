FROM node:20-alpine
COPY --chmod=755 rustfs rc /usr/local/bin/
ENV HOME=/tmp
USER 10001:10001
CMD ["rustfs", "/data"]
