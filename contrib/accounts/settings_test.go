package accounts

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// Options doubles as the accounts package settings declaration. The tags are
// part of the deployment contract: CICADEL_ACCOUNTS_<NAME>.
func TestOptionsSettingsContract(t *testing.T) {
	want := map[string]string{"IdleTimeout": "IDLE_TIMEOUT", "Cost": "BCRYPT_COST", "PreferredHasher": "PREFERRED_HASHER", "ArgonMemory": "ARGON_MEMORY", "ArgonIterations": "ARGON_ITERATIONS", "ArgonParallelism": "ARGON_PARALLELISM", "MinimumPasswordLength": "MINIMUM_PASSWORD_LENGTH", "CaseInsensitiveUsernames": "CASE_INSENSITIVE_USERNAMES", "StandardPasswordValidators": "STANDARD_PASSWORD_VALIDATORS", "DisablePasswordSimilarity": "DISABLE_PASSWORD_SIMILARITY", "DisableCommonPasswords": "DISABLE_COMMON_PASSWORDS", "DisableNumericPasswords": "DISABLE_NUMERIC_PASSWORDS", "SessionLifetime": "SESSION_LIFETIME", "RecoveryLifetime": "RECOVERY_LIFETIME",
		"MaxConcurrentPasswordChecks": "MAX_CONCURRENT_PASSWORD_CHECKS",
		"GoogleClientID":              "GOOGLE_CLIENT_ID", "GoogleClientSecret": "GOOGLE_CLIENT_SECRET,secret", "SocialSignup": "SOCIAL_SIGNUP", "LinkVerifiedEmail": "LINK_VERIFIED_EMAIL", "RegistrationEnabled": "REGISTRATION_ENABLED", "VerificationLifetime": "VERIFICATION_LIFETIME"}
	typ := reflect.TypeFor[Options]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag, tagged := field.Tag.Lookup("setting")
		if name, ok := want[field.Name]; ok != tagged || tag != name {
			t.Errorf("%s: setting tag %q, want %q", field.Name, tag, name)
		}
	}
}

func TestOptionsValidate(t *testing.T) {
	if err := (Options{}).Validate(); err != nil {
		t.Fatalf("zero options select defaults: %v", err)
	}
	if err := (Options{Cost: 16, SessionLifetime: time.Minute, RecoveryLifetime: time.Hour, IdleTimeout: time.Minute}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]Options{
		"cost":              {Cost: 9},
		"concurrent checks": {MaxConcurrentPasswordChecks: -1},
		"argon memory":      {ArgonMemory: 70000},
		"argon iterations":  {ArgonIterations: 7},
		"argon lanes":       {ArgonParallelism: 5},
		"minimum":           {MinimumPasswordLength: 129},
		"hasher":            {PreferredHasher: "unknown"},
		"idle":              {IdleTimeout: -time.Second},
		"session":           {SessionLifetime: 59 * time.Second},
		"recovery":          {RecoveryLifetime: -time.Minute},
	} {
		err := o.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "70000") || strings.Contains(err.Error(), "129") || strings.Contains(err.Error(), "unknown") {
			t.Errorf("%s: error includes submitted value: %v", name, err)
		}
	}
}
