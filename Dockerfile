FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /telemetry-service .

FROM scratch
COPY --from=build /telemetry-service /telemetry-service
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/telemetry-service"]
