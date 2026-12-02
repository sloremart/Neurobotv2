package config

import "strings"

// Valores de ejemplo de .env.example para la BD local. Un despliegue que copió el ejemplo sin cambiarlos
// deja la BD con una clave conocida (C-05). TestExamplePasswords_MatchEnvExample los mantiene al día.
const (
	exampleDBPassword     = "botpass"
	exampleDBRootPassword = "secret"
)

// minInternalAPIKeyLen: por debajo de 32 caracteres la clave de /api/internal/* deja de ser inviable de
// adivinar, y esa API se publica por el túnel (C-06).
const minInternalAPIKeyLen = 32

// SecurityWarnings devuelve los avisos de configuración insegura que no impiden arrancar. Son avisos y
// no fatales a propósito: tumbar el bot por esto cortaría producción. Ningún mensaje lleva el valor de
// un secreto, solo el nombre de la variable.
func (c *Config) SecurityWarnings() []string {
	var warnings []string

	if c.DBPassword == exampleDBPassword {
		warnings = append(warnings, "DB_PASSWORD es la de .env.example: cámbiala (BD local con PII)")
	}
	// Vacía, el compose cae a su valor por defecto, que es el mismo del ejemplo.
	if c.DBRootPassword == "" || c.DBRootPassword == exampleDBRootPassword {
		warnings = append(warnings, "DB_ROOT_PASSWORD vacía o la de .env.example: cámbiala (root de la BD local)")
	}

	if len(c.InternalAPIKey) < minInternalAPIKeyLen {
		warnings = append(warnings, "INTERNAL_API_KEY tiene menos de 32 caracteres: genera una con `openssl rand -hex 32`")
	}

	if !sqlServerEncryptsChannel(c.ExtDBEncrypt) {
		warnings = append(warnings, "EXTERNAL_DB_ENCRYPT no cifra el canal a SIESA: los datos clínicos viajan en claro (ver .env.example)")
	}

	// Sin la clave el flujo de resultados por API queda apagado (enlace de siempre).
	if c.ResultsAPIURL != "" && c.ResultsHashSecret == "" {
		warnings = append(warnings, "RESULTS_API_URL está definida pero RESULTS_HASH_SECRET está vacía: «Resultados» sigue con el enlace de siempre; genera la clave con `openssl rand -hex 32`")
	}

	// Sin el KYC Telnyx antepone un aviso en inglés a toda llamada y la limita (100/día). No hay API que
	// diga el nivel de la cuenta: el operador lo declara cuando Telnyx la verifica.
	if c.IVRProvider == IVRProviderTelnyx && !c.TelnyxAccountVerified {
		warnings = append(warnings, "IVR_PROVIDER=telnyx con TELNYX_ACCOUNT_VERIFIED distinta de true: sin el KYC Telnyx antepone un aviso en inglés a cada llamada")
	}

	return warnings
}

// sqlServerEncryptsChannel dice si el valor de "encrypt" cifra todo el canal TDS, con los mismos
// sinónimos que acepta go-mssqldb (msdsn.parseTLS). "false" cifra solo el login: los datos van en claro.
func sqlServerEncryptsChannel(encrypt string) bool {
	switch strings.ToLower(encrypt) {
	case "true", "strict", "mandatory", "yes", "1", "t":
		return true
	}
	return false
}
