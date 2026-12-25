package graphql

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/itzmetanjim/merganser/internal/api"
)

// Handler serves POST /api/graphql. A GET describes the schema.
func Handler(a *api.API) http.Handler {
	return a.GraphQL(func(ctx context.Context, body []byte) any {
		if body == nil {
			return Run(ctx, a, Request{Query: introspection})
		}
		var r Request
		if err := json.Unmarshal(body, &r); err != nil {
			return failed(&Error{Message: "Problems parsing JSON"})
		}
		return Run(ctx, a, r)
	})
}

const introspection = `query IntrospectionQuery { __schema { queryType { name } mutationType { name } subscriptionType { name } types { ...FullType } directives { name description locations args { ...InputValue } } } }
fragment FullType on __Type { kind name description fields(includeDeprecated: true) { name description args { ...InputValue } type { ...TypeRef } isDeprecated deprecationReason } inputFields { ...InputValue } interfaces { ...TypeRef } enumValues(includeDeprecated: true) { name description isDeprecated deprecationReason } possibleTypes { ...TypeRef } }
fragment InputValue on __InputValue { name description type { ...TypeRef } defaultValue }
fragment TypeRef on __Type { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name } } } } } } } }`
