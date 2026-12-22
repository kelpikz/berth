FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /berth .

FROM alpine:3.22
RUN apk add --no-cache git openssh-client ca-certificates docker-cli docker-cli-compose github-cli \
 && git config --system --add safe.directory '*' \
 && git config --system credential.https://github.com.helper '!gh auth git-credential'
COPY --from=build /berth /usr/local/bin/berth
WORKDIR /var/lib/berth
VOLUME /var/lib/berth
EXPOSE 9090
ENTRYPOINT ["berth", "-config", "/var/lib/berth/config.json", "-listen", "0.0.0.0:9090"]
