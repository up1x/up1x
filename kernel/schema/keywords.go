package schema

import "strings"

// shape says what the value of an applicator keyword holds.
type shape int

const (
	// one is a single schema.
	one shape = iota + 1
	// list is an array of schemas.
	list
	// named is an object whose member values are schemas.
	named
)

// applicators are the keywords of draft 2020-12 whose values hold schemas.
var applicators = map[string]shape{
	"$defs":                 named,
	"properties":            named,
	"patternProperties":     named,
	"dependentSchemas":      named,
	"additionalProperties":  one,
	"propertyNames":         one,
	"items":                 one,
	"contains":              one,
	"unevaluatedItems":      one,
	"unevaluatedProperties": one,
	"not":                   one,
	"if":                    one,
	"then":                  one,
	"else":                  one,
	"contentSchema":         one,
	"allOf":                 list,
	"anyOf":                 list,
	"oneOf":                 list,
	"prefixItems":           list,
}

// keywords are the other keywords of draft 2020-12.
var keywords = map[string]bool{
	// Core.
	"$schema": true, "$id": true, "$ref": true, "$anchor": true,
	"$dynamicRef": true, "$dynamicAnchor": true, "$vocabulary": true, "$comment": true,
	// Validation.
	"type": true, "const": true, "enum": true,
	"multipleOf": true, "maximum": true, "exclusiveMaximum": true, "minimum": true, "exclusiveMinimum": true,
	"maxLength": true, "minLength": true, "pattern": true,
	"maxItems": true, "minItems": true, "uniqueItems": true, "maxContains": true, "minContains": true,
	"maxProperties": true, "minProperties": true, "required": true, "dependentRequired": true,
	// Meta-data.
	"title": true, "description": true, "default": true, "deprecated": true,
	"readOnly": true, "writeOnly": true, "examples": true,
	// Format and content.
	"format": true, "contentEncoding": true, "contentMediaType": true,
}

// replaced names the keyword of draft 2020-12 that takes over from a
// keyword of an older draft.
var replaced = map[string]string{
	"definitions":      "$defs",
	"dependencies":     "dependentSchemas or dependentRequired",
	"additionalItems":  "prefixItems and items",
	"$recursiveRef":    "$dynamicRef",
	"$recursiveAnchor": "$dynamicAnchor",
}

// extensionPrefix starts the keywords up1x adds. Validation ignores them.
const extensionPrefix = "x-up1x-"

// keywordProblem returns why k cannot be a keyword, or "".
func keywordProblem(k string) string {
	if _, ok := applicators[k]; ok || keywords[k] || strings.HasPrefix(k, extensionPrefix) {
		return ""
	}
	if r, ok := replaced[k]; ok {
		return "keyword " + quote(k) + " is from an older draft; use " + r
	}
	return "unknown keyword " + quote(k) + "; only the keywords of JSON Schema 2020-12 and " + extensionPrefix + "* are allowed"
}

// injectedUnder are the applicators whose schemas each describe a value of
// their own, as opposed to one more view of the value the parent describes.
var injectedUnder = map[string]bool{
	"properties":           true,
	"patternProperties":    true,
	"additionalProperties": true,
	"items":                true,
	"prefixItems":          true,
}

// inPlaceApplicators are the applicators whose schemas apply to the same
// value as the schema that holds them and whose evaluated properties
// unevaluatedProperties sees. not is left out: what it evaluates does not
// count.
var inPlaceApplicators = []string{"allOf", "anyOf", "oneOf", "if", "then", "else", "dependentSchemas"}
