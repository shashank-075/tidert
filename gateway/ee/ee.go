// Package ee holds the TideRT gateway's enterprise features, under the TideRT
// Enterprise License (see LICENSE_EE.md at the root of the repository).
// Importing it registers every enterprise extension with the gateway.
package ee

import (
	_ "github.com/tidert/tidert/gateway/ee/billingapi"
	_ "github.com/tidert/tidert/gateway/ee/evalsapi"
	_ "github.com/tidert/tidert/gateway/ee/margin"
)
