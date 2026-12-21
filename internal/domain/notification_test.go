package domain_test

import (
	"errors"
	"testing"

	"github.com/zeayush/notification-system-go/internal/domain"
)

func TestAudience_Validate(t *testing.T) {
	t.Parallel()
	tooMany := make([]string, domain.MaxAudienceUserIDs+1)
	maxed := make([]string, domain.MaxAudienceUserIDs)

	tests := []struct {
		name    string
		a       domain.Audience
		wantErr bool
	}{
		{"all", domain.Audience{All: true}, false},
		{"attrs", domain.Audience{Attrs: map[string]string{"city": "BLR"}}, false},
		{"user ids", domain.Audience{UserIDs: []string{"guest_1"}}, false},
		{"exactly the max user ids", domain.Audience{UserIDs: maxed}, false},
		{"nothing set", domain.Audience{}, true},
		{"empty attrs counts as unset", domain.Audience{Attrs: map[string]string{}}, true},
		{"empty user id list", domain.Audience{UserIDs: []string{}}, true},
		{"all and attrs", domain.Audience{All: true, Attrs: map[string]string{"tier": "gold"}}, true},
		{"all and user ids", domain.Audience{All: true, UserIDs: []string{"guest_1"}}, true},
		{"too many user ids", domain.Audience{UserIDs: tooMany}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.a.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() = %v; wantErr %v", err, tt.wantErr)
			}
			var ve *domain.ValidationError
			if err != nil && !errors.As(err, &ve) {
				t.Fatalf("Validate() error %T; want *ValidationError", err)
			}
		})
	}
}
