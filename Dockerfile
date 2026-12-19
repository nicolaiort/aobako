FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /aobako .
FROM scratch
COPY LICENSE NOTICE /usr/share/licenses/aobako/
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /aobako /aobako
USER 10001:10001
ENV DATA_DIR=/data
EXPOSE 8080
ENTRYPOINT ["/aobako"]
