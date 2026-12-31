FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
# A change that fails its tests never becomes a running site.
RUN go vet ./... && go test ./...
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /watercooler .

FROM scratch
COPY --from=build /watercooler /watercooler
ENV WATERCOOLER_DIR=/app
EXPOSE 4747
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --start-interval=1s CMD ["/watercooler", "check"]
ENTRYPOINT ["/watercooler", "serve", "-in-container", "-addr", "0.0.0.0:4747"]
