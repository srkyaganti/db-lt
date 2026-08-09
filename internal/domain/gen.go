// Package domain holds the types every variant shares: the integer enums, the
// money representation, and the result structs the seven implementations all
// materialise. It carries no struct tags — GORM, sqlx and bun tags live on
// separate model types in internal/model, so that no variant's scan targets are
// shaped by another variant's library.
package domain

//go:generate go run github.com/srkyaganti/db-lt/cmd/schemagen -in enums.yaml -root ../..
