package main

import (
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"github.com/Watchdog0x/jabridge/internal/propdefs"
)

// Catalog properties without a hand-written definition are read through
// Jabra's published property definitions (internal/propdefs). Those rows are
// read-only: the definitions say how to read a value, and nothing here
// authorizes a write.
const definitionReadOnlyReason = "Read through Jabra's published property definitions; Jabridge cannot change it yet."

// definitionQuery sends one GNP query for a definition read and returns the
// reply payload.
type definitionQuery func(class, op byte, request []byte) ([]byte, error)

var (
	// A listing stops adding definition rows after this long, or after this
	// many device queries fail in a row, like the diagnostics read budget.
	definitionSnapshotBudget   = 10 * time.Second
	definitionSnapshotFailures = 3
)

type definitionReadKey struct {
	class, op byte
	request   string
}

// activeChoiceDefinitions lists the hand-written choice rows that can appear
// for a device. Rows bound to an exact dongle profile are absent on every
// other dongle, so they must not hide a definition there.
func activeChoiceDefinitions(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) []choiceSettingDefinition {
	var active []choiceSettingDefinition
	for _, definition := range choiceSettingDefinitions(scope) {
		if definition.DongleExactProfile && !matchingDongleSettingModel(device, capabilities) {
			continue
		}
		active = append(active, definition)
	}
	return active
}

// definitionCoveredProperties lists the catalog properties the hand-written
// rows of a scope already handle on a device. They never get a definition
// row, even when their hand-written read fails.
func definitionCoveredProperties(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) map[string]bool {
	covered := map[string]bool{}
	for _, definition := range settingDefinitions(scope) {
		for _, name := range definition.CatalogProperties {
			covered[name] = true
		}
	}
	for _, definition := range activeChoiceDefinitions(device, scope, capabilities) {
		for _, name := range definition.CatalogProperties {
			covered[name] = true
		}
	}
	if scope == settingScopeHeadset {
		for _, definition := range headsetTextSettingDefinitions {
			for _, name := range definition.CatalogProperties {
				covered[name] = true
			}
		}
		covered["currentVoiceLanguage"] = true
		covered["equalizerConfig"] = true
	}
	return covered
}

// staticSettingKeys lists the keys hand-written rows use for a scope.
func staticSettingKeys(scope settingScope) map[string]bool {
	keys := map[string]bool{}
	for _, definition := range settingDefinitions(scope) {
		keys[definition.Key] = true
	}
	for _, definition := range choiceSettingDefinitions(scope) {
		keys[definition.Key] = true
	}
	if scope == settingScopeHeadset {
		keys["equalizer"] = true
		keys["voice-language"] = true
		for _, definition := range headsetTextSettingDefinitions {
			keys[definition.Key] = true
		}
	}
	return keys
}

func staticSettingActiveForCatalog(scope settingScope, capabilities *modelcatalog.Capabilities, properties []string) bool {
	if capabilities == nil || scope != settingScopeHeadset || len(properties) == 0 {
		return true
	}
	_, ok := firstCatalogProperty(capabilities, properties)
	return ok
}

// staticSettingReads lists the default-address queries hand-written rows send
// on a device. Rows with an explicit non-zero Destination target a separate
// endpoint (such as a controller or docked headset) and must not shadow
// default-address property definitions.
func staticSettingReads(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) map[definitionReadKey]bool {
	reads := map[definitionReadKey]bool{}
	for _, definition := range settingDefinitions(scope) {
		if definition.Destination != 0 || !staticSettingActiveForCatalog(scope, capabilities, definition.CatalogProperties) {
			continue
		}
		reads[definitionReadKey{definition.Class, definition.Op, string(definition.Request)}] = true
	}
	for _, definition := range activeChoiceDefinitions(device, scope, capabilities) {
		if definition.Destination != 0 || !staticSettingActiveForCatalog(scope, capabilities, definition.CatalogProperties) {
			continue
		}
		reads[definitionReadKey{definition.Class, definition.Op, string(definition.Request)}] = true
	}
	if scope == settingScopeHeadset {
		for _, definition := range headsetTextSettingDefinitions {
			if definition.Destination != 0 || !staticSettingActiveForCatalog(scope, capabilities, definition.CatalogProperties) {
				continue
			}
			reads[definitionReadKey{definition.Class, definition.Op, ""}] = true
		}
		if staticSettingActiveForCatalog(scope, capabilities, []string{"currentVoiceLanguage"}) {
			reads[definitionReadKey{gnpClassConfig, 0x74, ""}] = true
		}
	}
	return reads
}

// definitionSettingKey turns an SDK property name into a setting key:
// ancAmbienceMode becomes anc-ambience-mode, 24HourFormat becomes
// 24-hour-format.
func definitionSettingKey(name string) string {
	runes := []rune(name)
	var key strings.Builder
	for i, r := range runes {
		switch {
		case unicode.IsUpper(r):
			if i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) ||
				unicode.IsUpper(runes[i-1]) && i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
				key.WriteByte('-')
			}
			key.WriteRune(unicode.ToLower(r))
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			key.WriteRune(r)
		default:
			key.WriteByte('-')
		}
	}
	return strings.Trim(key.String(), "-")
}

var settingLabelAcronyms = map[string]bool{"anc": true, "usb": true, "hid": true, "led": true, "dect": true, "ms": true, "pc": true, "bt": true, "nfc": true, "eq": true, "uc": true, "dsp": true, "id": true, "ptt": true, "hd": true, "le": true}

// definitionSettingLabel builds a label from the catalog setting ID, falling
// back to the property name: ANC_AMBIENCE_MODE becomes "ANC ambience mode".
func definitionSettingLabel(property modelcatalog.Property, name string) string {
	words := strings.FieldsFunc(strings.ToLower(property.SettingID), func(r rune) bool { return r == '_' || r == ' ' })
	if len(words) == 0 {
		words = strings.Split(definitionSettingKey(name), "-")
	}
	for i, word := range words {
		switch {
		case settingLabelAcronyms[word]:
			words[i] = strings.ToUpper(word)
		case i == 0 && word != "":
			words[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	return modelcatalog.DisplayText(strings.Join(words, " "))
}

func sharedCatalogSettingID(capabilities *modelcatalog.Capabilities, settingID string) bool {
	if capabilities == nil || strings.TrimSpace(settingID) == "" {
		return false
	}
	count := 0
	for _, property := range capabilities.Properties {
		if strings.EqualFold(property.SettingID, settingID) {
			count++
			if count > 1 {
				return true
			}
		}
	}
	return false
}

func definitionSettingLabelForCatalog(capabilities *modelcatalog.Capabilities, property modelcatalog.Property, name string) string {
	if sharedCatalogSettingID(capabilities, property.SettingID) {
		return definitionSettingLabel(modelcatalog.Property{}, name)
	}
	return definitionSettingLabel(property, name)
}

// readDefinitionSettings lists the catalog properties of a device that no
// hand-written row covers, read through Jabra's property definitions.
func readDefinitionSettings(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) []deviceSettingValue {
	return readDefinitionSettingsSnapshot(device, scope, capabilities, definitionDeviceQuery(device))
}

func definitionDeviceQuery(device *jabra_DeviceInfo) definitionQuery {
	return func(class, op byte, request []byte) ([]byte, error) {
		h, destination, err := settingPartTransport(device, "model-setting", 0)
		if err != nil {
			return nil, err
		}
		defer h.close()
		return gnpQueryPayloadWithDataTimeout(h, destination, nextSeq(), class, op, request, gnpQueryTimeout(destination))
	}
}

type definitionCandidate struct {
	name     string
	key      string
	property propdefs.Property
	catalog  modelcatalog.Property
}

// definitionCandidates lists the catalog properties of a scope that a
// definition can read and no hand-written row handles, in property-name
// order. A property is left out when a hand-written row covers it, shares its
// key or its first query, when its definition is ineligible, when its value
// kind is not exposed, or when its name identifies the unit.
func definitionCandidates(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) []definitionCandidate {
	if device == nil || capabilities == nil || scope == settingScopeController {
		return nil
	}
	covered, keys, reads := definitionCoveredProperties(device, scope, capabilities), staticSettingKeys(scope), staticSettingReads(device, scope, capabilities)
	names := make([]string, 0, len(capabilities.Properties))
	for name := range capabilities.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	var candidates []definitionCandidate
	for _, name := range names {
		if covered[name] || propdefs.Sensitive(name) {
			continue
		}
		property, ok := propdefs.Lookup(name)
		if !ok || property.Kind() == propdefs.KindOther || propdefs.Eligible(property) != nil {
			continue
		}
		key := definitionSettingKey(name)
		if keys[key] {
			continue
		}
		first, ok := propdefs.FirstQuery(property)
		if !ok || reads[definitionReadKey{first.Class, first.Op, string(first.Request)}] {
			continue
		}
		candidates = append(candidates, definitionCandidate{name: name, key: key, property: property, catalog: capabilities.Properties[name]})
	}
	return candidates
}

// readDefinitionSettingsSnapshot is readDefinitionSettings with the device
// query injected. Rows come in property-name order; a property the device
// does not answer is left out.
func readDefinitionSettingsSnapshot(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities, query definitionQuery) []deviceSettingValue {
	if device == nil {
		return nil
	}
	// One query per distinct (class, op, request) per snapshot. Only fresh
	// device failures count towards the stop.
	type result struct {
		payload []byte
		err     error
	}
	cache := map[definitionReadKey]result{}
	failures := 0
	cached := propdefs.QuerierFunc(func(class, op byte, request []byte) ([]byte, error) {
		key := definitionReadKey{class, op, string(request)}
		answer, found := cache[key]
		if !found {
			answer.payload, answer.err = query(class, op, request)
			cache[key] = answer
			if answer.err != nil {
				failures++
			} else {
				failures = 0
			}
		}
		return answer.payload, answer.err
	})

	start := time.Now()
	var rows []deviceSettingValue
	for _, candidate := range definitionCandidates(device, scope, capabilities) {
		if failures >= definitionSnapshotFailures || time.Since(start) > definitionSnapshotBudget {
			break
		}
		value, err := propdefs.Read(cached, candidate.property)
		if err != nil {
			continue
		}
		if row, ok := definitionSettingRow(device, scope, candidate.key, candidate.property, candidate.catalog, capabilities, value); ok {
			rows = append(rows, row)
		}
	}
	return rows
}

// definitionSettingRow presents a definition value with the existing row
// kinds: booleans as on/off rows, enums as choices, whole numbers as text.
// Every row is read-only.
func definitionSettingRow(device *jabra_DeviceInfo, scope settingScope, key string, property propdefs.Property, catalog modelcatalog.Property, capabilities *modelcatalog.Capabilities, value any) (deviceSettingValue, bool) {
	label := definitionSettingLabelForCatalog(capabilities, catalog, property.Name)
	metadata := bindSettingCatalogMetadata(device, key, 0, catalog, capabilities)
	provenance := settingProvenance{Sources: settingSourceCatalog | settingSourceDeviceRead | settingSourceDefinition, Reason: definitionReadOnlyReason}
	if exactSettingProfile(capabilities) {
		provenance.Sources |= settingSourceExactProfile
	}
	names := []string{property.Name}
	switch property.Kind() {
	case propdefs.KindBool:
		on, ok := propdefs.AsBool(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		return deviceSettingValue{Boolean: &boolSettingValue{
			Catalog: metadata, Provenance: provenance, Value: on,
			Definition: boolSettingDefinition{Key: key, Label: label, Scope: scope, CatalogProperties: names},
		}}, true
	case propdefs.KindEnum:
		text, ok := propdefs.AsString(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		choices := make([]settingChoice, 0, len(property.ValueType.Enum))
		for _, name := range property.EnumValues() {
			choices = append(choices, settingChoice{Name: name, CatalogValue: name})
		}
		if len(catalog.PossibleValues) > 0 {
			choices = choicesAllowedByCatalog(choices, catalog.PossibleValues)
		}
		row := choiceSettingValue{
			Catalog: metadata, Provenance: provenance, ChoiceIndex: -1,
			Definition: choiceSettingDefinition{Key: key, Label: label, Scope: scope, CatalogProperties: names},
		}
		for index := range choices {
			choices[index].Raw = byte(index)
			if choices[index].Name == text {
				row.ChoiceIndex, row.Raw = index, byte(index)
			}
		}
		row.Definition.Choices = choices
		if row.ChoiceIndex < 0 {
			row.FallbackName = text
			row.Provenance.Reason = "The device reports a value Jabra's model data does not list for this firmware."
		}
		return deviceSettingValue{Choice: &row}, true
	case propdefs.KindInteger:
		number, ok := propdefs.AsInt(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		return deviceSettingValue{Text: &textSettingValue{
			Catalog: metadata, Provenance: provenance, Value: strconv.FormatInt(number, 10),
			Definition: textSettingDefinition{Key: key, Label: label, CatalogProperties: names},
		}}, true
	}
	return deviceSettingValue{}, false
}
