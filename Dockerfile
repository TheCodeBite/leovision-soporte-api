# Imagen mínima: solo el programa compilado, sin sistema operativo ni herramientas.
FROM golang:1.24-alpine AS compilar
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /soporte .

FROM scratch
COPY --from=compilar /soporte /soporte
USER 65534
ENTRYPOINT ["/soporte"]
