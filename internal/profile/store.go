package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/google/uuid"
	"kafkalet/internal/apperr"
	"kafkalet/internal/config"
)

type storeData struct {
	ActiveProfileID string    `json:"activeProfileID"`
	Profiles        []Profile `json:"profiles"`
}

// Store is a thread-safe CRUD store for profiles backed by a JSON file.
type Store struct {
	path string
	mu   sync.RWMutex
	data storeData
}

// NewStore creates a Store, loading existing data from disk.
func NewStore() (*Store, error) {
	path, err := config.ProfilesFilePath()
	if err != nil {
		return nil, fmt.Errorf("profiles store: %w", err)
	}
	s := &Store{path: path}
	if err := s.load(); err != nil {
		return nil, err
	}
	if err := s.migrateInlineSecrets(); err != nil {
		return nil, err
	}
	return s, nil
}

// scrubBroker removes secrets that travel inside the broker struct (the UI sends
// truststore passwords as part of TLSConfig). They are kept in the keychain only
// and must never reach profiles.json.
func scrubBroker(b *Broker) {
	b.TLS.TruststorePassword = ""
	b.SchemaRegistry.TLS.TruststorePassword = ""
}

func scrubProfile(p *Profile) {
	for i := range p.Brokers {
		scrubBroker(&p.Brokers[i])
	}
}

// migrateInlineSecrets moves truststore passwords that older versions wrote to
// profiles.json in plaintext into the keychain, then rewrites the file without them.
// A password already in the keychain wins (it is the one the app has been using).
func (s *Store) migrateInlineSecrets() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for i := range s.data.Profiles {
		p := &s.data.Profiles[i]
		for j := range p.Brokers {
			b := &p.Brokers[j]
			if pw := b.TLS.TruststorePassword; pw != "" {
				if cur, err := GetTruststorePassword(p.ID, b.ID); err != nil || cur == "" {
					if err := SaveTruststorePassword(p.ID, b.ID, pw); err != nil {
						return fmt.Errorf("migrate truststore password to keychain: %w", err)
					}
				}
				changed = true
			}
			if pw := b.SchemaRegistry.TLS.TruststorePassword; pw != "" {
				if cur, err := GetSchemaRegistryTruststorePassword(p.ID, b.ID); err != nil || cur == "" {
					if err := SaveSchemaRegistryTruststorePassword(p.ID, b.ID, pw); err != nil {
						return fmt.Errorf("migrate schema registry truststore password to keychain: %w", err)
					}
				}
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}
	return s.save()
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		s.data = storeData{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read profiles: %w", err)
	}
	return json.Unmarshal(data, &s.data)
}

// save writes atomically: write to .tmp then rename. Inline secrets are always
// scrubbed first, whichever path put them in memory.
func (s *Store) save() error {
	for i := range s.data.Profiles {
		scrubProfile(&s.data.Profiles[i])
	}
	data, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write profiles tmp: %w", err)
	}
	return os.Rename(tmp, s.path)
}

// List returns a copy of all profiles.
func (s *Store) List() []Profile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]Profile, len(s.data.Profiles))
	copy(result, s.data.Profiles)
	return result
}

// Get returns a copy of the profile with the given id.
func (s *Store) Get(id string) (*Profile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == id {
			p := s.data.Profiles[i]
			return &p, nil
		}
	}
	return nil, apperr.NotFound("profile", id)
}

// ActiveProfile returns the currently active profile, or nil if none exist.
func (s *Store) ActiveProfile() (*Profile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.data.Profiles) == 0 {
		return nil, nil
	}
	id := s.data.ActiveProfileID
	if id == "" {
		p := s.data.Profiles[0]
		return &p, nil
	}
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == id {
			p := s.data.Profiles[i]
			return &p, nil
		}
	}
	return nil, nil
}

// ActiveProfileID returns the active profile ID.
func (s *Store) ActiveProfileID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.ActiveProfileID
}

// Create adds a new profile. Assigns a UUID if ID is empty.
func (s *Store) Create(p Profile) (Profile, error) {
	if strings.TrimSpace(p.Name) == "" {
		return Profile{}, apperr.Required("profile name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p.Name = strings.TrimSpace(p.Name)
	if p.ID == "" {
		p.ID = uuid.NewString()
	}
	if p.Brokers == nil {
		p.Brokers = []Broker{}
	}
	s.data.Profiles = append(s.data.Profiles, p)
	if s.data.ActiveProfileID == "" {
		s.data.ActiveProfileID = p.ID
	}
	return p, s.save()
}

// Update replaces the profile with matching ID.
func (s *Store) Update(p Profile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == p.ID {
			s.data.Profiles[i] = p
			return s.save()
		}
	}
	return apperr.NotFound("profile", p.ID)
}

// Delete removes a profile. If it was active, promotes the next profile.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, p := range s.data.Profiles {
		if p.ID == id {
			s.data.Profiles = append(s.data.Profiles[:i], s.data.Profiles[i+1:]...)
			if s.data.ActiveProfileID == id {
				s.data.ActiveProfileID = ""
				if len(s.data.Profiles) > 0 {
					s.data.ActiveProfileID = s.data.Profiles[0].ID
				}
			}
			return s.save()
		}
	}
	return apperr.NotFound("profile", id)
}

// SetActive marks the given profile as active.
func (s *Store) SetActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Profiles {
		if p.ID == id {
			s.data.ActiveProfileID = id
			return s.save()
		}
	}
	return apperr.NotFound("profile", id)
}

// AddBroker appends a broker to the profile. Assigns a UUID if broker ID is empty.
func (s *Store) AddBroker(profileID string, b Broker) (Broker, error) {
	if strings.TrimSpace(b.Name) == "" {
		return Broker{}, apperr.Required("broker name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b.Name = strings.TrimSpace(b.Name)
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	if b.Addresses == nil {
		b.Addresses = []string{}
	}
	scrubBroker(&b)
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			s.data.Profiles[i].Brokers = append(s.data.Profiles[i].Brokers, b)
			return b, s.save()
		}
	}
	return Broker{}, apperr.NotFound("profile", profileID)
}

// UpdateBroker replaces a broker within a profile.
func (s *Store) UpdateBroker(profileID string, b Broker) error {
	scrubBroker(&b)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == b.ID {
					s.data.Profiles[i].Brokers[j] = b
					return s.save()
				}
			}
			return apperr.NotFound("broker", b.ID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// AddBrokerCredential appends a named credential to a broker. Assigns a UUID if ID is empty.
func (s *Store) AddBrokerCredential(profileID, brokerID string, c NamedCredential) (NamedCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = uuid.NewString()
	}
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					s.data.Profiles[i].Brokers[j].Credentials = append(
						s.data.Profiles[i].Brokers[j].Credentials, c,
					)
					return c, s.save()
				}
			}
			return NamedCredential{}, apperr.NotFound("broker", brokerID)
		}
	}
	return NamedCredential{}, apperr.NotFound("profile", profileID)
}

// DeleteBrokerCredential removes a named credential from a broker.
func (s *Store) DeleteBrokerCredential(profileID, brokerID, credentialID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					creds := s.data.Profiles[i].Brokers[j].Credentials
					for k, c := range creds {
						if c.ID == credentialID {
							s.data.Profiles[i].Brokers[j].Credentials = append(creds[:k], creds[k+1:]...)
							if s.data.Profiles[i].Brokers[j].ActiveCredentialID == credentialID {
								s.data.Profiles[i].Brokers[j].ActiveCredentialID = ""
							}
							return s.save()
						}
					}
					return apperr.NotFound("credential", credentialID)
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// SetActiveBrokerCredential sets the active credential ID for a broker.
func (s *Store) SetActiveBrokerCredential(profileID, brokerID, credentialID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					// validate credentialID exists
					found := false
					for _, c := range s.data.Profiles[i].Brokers[j].Credentials {
						if c.ID == credentialID {
							found = true
							break
						}
					}
					if !found {
						return apperr.NotFound("credential", credentialID)
					}
					s.data.Profiles[i].Brokers[j].ActiveCredentialID = credentialID
					return s.save()
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// ClearActiveBrokerCredential resets the active credential for a broker back to default (broker-level SASL).
func (s *Store) ClearActiveBrokerCredential(profileID, brokerID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					s.data.Profiles[i].Brokers[j].ActiveCredentialID = ""
					return s.save()
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// SaveTopicGroup creates or updates a topic group for a broker (upsert by ID).
func (s *Store) SaveTopicGroup(profileID, brokerID string, g TopicGroup) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g.ID == "" {
		g.ID = uuid.NewString()
	}
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					groups := s.data.Profiles[i].Brokers[j].TopicGroups
					for k := range groups {
						if groups[k].ID == g.ID {
							s.data.Profiles[i].Brokers[j].TopicGroups[k] = g
							return s.save()
						}
					}
					s.data.Profiles[i].Brokers[j].TopicGroups = append(groups, g)
					return s.save()
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// DeleteTopicGroup removes a topic group from a broker.
func (s *Store) DeleteTopicGroup(profileID, brokerID, groupID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					groups := s.data.Profiles[i].Brokers[j].TopicGroups
					for k, tg := range groups {
						if tg.ID == groupID {
							s.data.Profiles[i].Brokers[j].TopicGroups = append(groups[:k], groups[k+1:]...)
							return s.save()
						}
					}
					return apperr.NotFound("topic group", groupID)
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// PinTopic adds a topic to the broker's pinned list (if not already pinned).
func (s *Store) PinTopic(profileID, brokerID, topic string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					for _, t := range s.data.Profiles[i].Brokers[j].PinnedTopics {
						if t == topic {
							return nil // already pinned
						}
					}
					s.data.Profiles[i].Brokers[j].PinnedTopics = append(
						s.data.Profiles[i].Brokers[j].PinnedTopics, topic,
					)
					return s.save()
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// UnpinTopic removes a topic from the broker's pinned list.
func (s *Store) UnpinTopic(profileID, brokerID, topic string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			for j := range s.data.Profiles[i].Brokers {
				if s.data.Profiles[i].Brokers[j].ID == brokerID {
					pinned := s.data.Profiles[i].Brokers[j].PinnedTopics
					for k, t := range pinned {
						if t == topic {
							s.data.Profiles[i].Brokers[j].PinnedTopics = append(pinned[:k], pinned[k+1:]...)
							return s.save()
						}
					}
					return nil // not pinned, no-op
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}

// DeleteBroker removes a broker from a profile.
func (s *Store) DeleteBroker(profileID, brokerID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Profiles {
		if s.data.Profiles[i].ID == profileID {
			brokers := s.data.Profiles[i].Brokers
			for j, b := range brokers {
				if b.ID == brokerID {
					s.data.Profiles[i].Brokers = append(brokers[:j], brokers[j+1:]...)
					return s.save()
				}
			}
			return apperr.NotFound("broker", brokerID)
		}
	}
	return apperr.NotFound("profile", profileID)
}
