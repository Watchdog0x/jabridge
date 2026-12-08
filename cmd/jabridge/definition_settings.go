package main

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Watchdog0x/jabridge/internal/history"
	"github.com/Watchdog0x/jabridge/internal/modelcatalog"
	"github.com/Watchdog0x/jabridge/internal/propdefs"
)

// Catalog properties without a hand-written definition are read—and when all
// exact-firmware and propdefs safety gates pass, safely written with immediate
// readback—through Jabra's published property definitions (internal/propdefs).
const (
	definitionReadOnlyReason       = "Read through Jabra's published property definitions; Jabridge cannot change it yet."
	definitionExactFirmwareReason  = "Editing needs Jabra's model data for this exact firmware."
	definitionDongleReadOnlyReason = "Changing this is not enabled on this dongle."
	definitionProbeReadOnlyReason  = "Discovered on this camera through Jabra's published property definitions; read-only until model data confirms allowed writes."
)

// definitionQuery sends one GNP query on the device's default destination and
// returns the reply payload.
type definitionQuery func(class, op byte, request []byte) ([]byte, error)

// definitionAddressQuery sends one GNP query with an optional destination
// address override (0 uses the device's default destination; 1..4 target an
// explicit sub-component address).
type definitionAddressQuery func(address, class, op byte, request []byte) ([]byte, error)

// definitionIO abstracts a held GNP transport used by setDefinitionSetting so
// pre-write read, optional read-modify-write, write command, and readback
// verification execute on the same verified handle and stay unit-testable.
type definitionIO interface {
	propdefs.Writer
	VerifyReadback() error
}

// definitionWriteIO opens a verified transport for a dynamic definition write.
// Tests override this hook to exercise the full write + readback + evidence
// pipeline without physical HID hardware.
var definitionWriteIO = realDefinitionWriteIO

// videoProbePropertyNames is the small read-only discovery probe list run for
// direct USB Video devices whose public Jabra V4 schema declares zero
// properties (for example PanaCast 20). Probed rows are always read-only.
var videoProbePropertyNames = []string{
	"runtimeZoomMode",
	"zoomMode",
	"hdrEnabled",
	"runtimeZoomMode2",
	"zoomMode2",
	"cameraVideoFlicker",
	"cameraTransitionStyle",
	"whiteboardZoomEnabled",
}

var (
	// A listing stops adding definition rows after this long, or after this
	// many device queries fail in a row, like the diagnostics read budget.
	definitionSnapshotBudget   = 10 * time.Second
	definitionSnapshotFailures = 3
)

type definitionReadKey struct {
	address   byte
	class, op byte
	request   string
}

// dongleSettingsWriteAllowed reports whether a dongle is permitted to receive
// dynamic property-definition writes. Only hardware-qualified write-enabled
// dongles are allowed; unvalidated dongles remain strictly read-only.
func dongleSettingsWriteAllowed(device *jabra_DeviceInfo) bool {
	if device == nil || !device.isDongle {
		return false
	}
	return supportsExperimentalDongleWrites(device.productID)
}

// activeChoiceDefinitions lists the hand-written choice rows that can appear
// for a device. Rows bound to an exact dongle profile are absent on every
// other dongle, so they must not hide a definition there.
func activeChoiceDefinitions(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) []choiceSettingDefinition {
	sourceScope := scope
	if scope == settingScopeController {
		sourceScope = settingScopeHeadset
	}
	var active []choiceSettingDefinition
	for _, definition := range choiceSettingDefinitions(sourceScope) {
		if scope == settingScopeController && definition.Destination != 3 {
			continue
		}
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
		if scope == settingScopeController && definition.Destination != 3 {
			continue
		}
		for _, name := range definition.CatalogProperties {
			covered[name] = true
		}
	}
	for _, definition := range activeChoiceDefinitions(device, scope, capabilities) {
		for _, name := range definition.CatalogProperties {
			covered[name] = true
		}
	}
	if scope == settingScopeHeadset || scope == settingScopeController {
		for _, definition := range headsetTextSettingDefinitions {
			if scope == settingScopeController && definition.Destination != 3 {
				continue
			}
			for _, name := range definition.CatalogProperties {
				covered[name] = true
			}
		}
		if scope == settingScopeHeadset {
			covered["currentVoiceLanguage"] = true
			covered["equalizerConfig"] = true
		}
	}
	return covered
}

// staticSettingKeys lists the keys hand-written rows use for a scope.
func staticSettingKeys(scope settingScope) map[string]bool {
	keys := map[string]bool{}
	for _, definition := range settingDefinitions(scope) {
		if scope == settingScopeController && definition.Destination != 3 {
			continue
		}
		keys[definition.Key] = true
	}
	sourceScope := scope
	if scope == settingScopeController {
		sourceScope = settingScopeHeadset
	}
	for _, definition := range choiceSettingDefinitions(sourceScope) {
		if scope == settingScopeController && definition.Destination != 3 {
			continue
		}
		keys[definition.Key] = true
	}
	if scope == settingScopeHeadset {
		keys["equalizer"] = true
		keys["voice-language"] = true
		for _, definition := range headsetTextSettingDefinitions {
			keys[definition.Key] = true
		}
	} else if scope == settingScopeController {
		for _, definition := range headsetTextSettingDefinitions {
			if definition.Destination == 3 {
				keys[definition.Key] = true
			}
		}
	}
	return keys
}

func staticSettingActiveForCatalog(scope settingScope, capabilities *modelcatalog.Capabilities, properties []string) bool {
	if capabilities == nil || (scope != settingScopeHeadset && scope != settingScopeController) || len(properties) == 0 {
		return true
	}
	_, ok := firstCatalogProperty(capabilities, properties)
	return ok
}

// staticSettingReads lists the (destination, class, op, request) queries
// hand-written rows send on a device so definitions targeting the same
// register and address do not duplicate them, while separate addresses (such
// as controller address 3 vs headset default address 0) never shadow each other.
func staticSettingReads(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) map[definitionReadKey]bool {
	reads := map[definitionReadKey]bool{}
	for _, definition := range settingDefinitions(scope) {
		if scope == settingScopeController && definition.Destination != 3 {
			continue
		}
		if !staticSettingActiveForCatalog(scope, capabilities, definition.CatalogProperties) {
			continue
		}
		reads[definitionReadKey{definition.Destination, definition.Class, definition.Op, string(definition.Request)}] = true
	}
	for _, definition := range activeChoiceDefinitions(device, scope, capabilities) {
		if !staticSettingActiveForCatalog(scope, capabilities, definition.CatalogProperties) {
			continue
		}
		reads[definitionReadKey{definition.Destination, definition.Class, definition.Op, string(definition.Request)}] = true
	}
	if scope == settingScopeHeadset || scope == settingScopeController {
		for _, definition := range headsetTextSettingDefinitions {
			if scope == settingScopeController && definition.Destination != 3 {
				continue
			}
			if !staticSettingActiveForCatalog(scope, capabilities, definition.CatalogProperties) {
				continue
			}
			reads[definitionReadKey{definition.Destination, definition.Class, definition.Op, ""}] = true
		}
		if scope == settingScopeHeadset && staticSettingActiveForCatalog(scope, capabilities, []string{"currentVoiceLanguage"}) {
			reads[definitionReadKey{0, gnpClassConfig, 0x74, ""}] = true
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

var settingLabelAcronyms = map[string]bool{"anc": true, "usb": true, "hid": true, "led": true, "dect": true, "ms": true, "pc": true, "bt": true, "nfc": true, "eq": true, "uc": true, "dsp": true, "id": true, "ptt": true, "hd": true, "le": true, "hdr": true, "ptz": true}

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
// hand-written row covers, read through Jabra's property definitions (with
// full multi-address 1..4 and camera class 0x26 routing, plus safe read-only
// camera discovery for Video devices with an empty catalog).
func readDefinitionSettings(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) []deviceSettingValue {
	return readDefinitionSettingsSnapshotWithAddress(device, scope, capabilities, definitionDeviceAddressQuery(device))
}

func definitionDeviceQuery(device *jabra_DeviceInfo) definitionQuery {
	addressed := definitionDeviceAddressQuery(device)
	return func(class, op byte, request []byte) ([]byte, error) {
		return addressed(0, class, op, request)
	}
}

func definitionDeviceAddressQuery(device *jabra_DeviceInfo) definitionAddressQuery {
	return func(address, class, op byte, request []byte) ([]byte, error) {
		h, destination, err := settingPartTransport(device, "model-setting", address)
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
	probed   bool
}

func definitionCandidateAllowedForScope(device *jabra_DeviceInfo, scope settingScope, first propdefs.Query) bool {
	if device == nil {
		return false
	}
	if scope == settingScopeController {
		return first.Address == 3
	}
	if scope == settingScopeDongle || device.isDongle {
		return first.Address == 0 && first.Class != 0x26
	}
	if device.deviceConnection == deviceConnectionType_BT {
		// Wireless children behind a dongle or DECT base already route through
		// the parent to destination 4; never allow an explicit address override
		// that could redirect traffic to the parent dongle or base.
		return first.Address == 0
	}
	return first.Address <= 4
}

func isEmptyCatalogVideoDevice(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) bool {
	return device != nil && !device.isDongle && device.deviceConnection != deviceConnectionType_BT &&
		scope == settingScopeHeadset && capabilities != nil &&
		strings.EqualFold(capabilities.DeviceType, "Video") && len(capabilities.Properties) == 0
}

// definitionCandidates lists default-address (address == 0) definition
// candidates for callers that use a non-addressed Querier (such as
// device_diagnostics.go).
func definitionCandidates(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) []definitionCandidate {
	return buildDefinitionCandidates(device, scope, capabilities, false)
}

// definitionCandidatesAll lists all scope-eligible definition candidates,
// including explicit GNP address overrides (1..4) and the read-only discovery
// probe for Video devices with an empty catalog.
func definitionCandidatesAll(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities) []definitionCandidate {
	return buildDefinitionCandidates(device, scope, capabilities, true)
}

func buildDefinitionCandidates(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities, allowAddressOverrides bool) []definitionCandidate {
	if device == nil || capabilities == nil {
		return nil
	}
	if scope == settingScopeController && !allowAddressOverrides {
		return nil
	}
	covered, keys, reads := definitionCoveredProperties(device, scope, capabilities), staticSettingKeys(scope), staticSettingReads(device, scope, capabilities)

	var names []string
	probed := false
	if isEmptyCatalogVideoDevice(device, scope, capabilities) {
		names = append(names, videoProbePropertyNames...)
		probed = true
	} else {
		names = make([]string, 0, len(capabilities.Properties))
		for name := range capabilities.Properties {
			names = append(names, name)
		}
		sort.Strings(names)
	}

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
		if !ok {
			continue
		}
		if !allowAddressOverrides && first.Address != 0 {
			continue
		}
		if !definitionCandidateAllowedForScope(device, scope, first) {
			continue
		}
		if reads[definitionReadKey{first.Address, first.Class, first.Op, string(first.Request)}] {
			continue
		}
		candidates = append(candidates, definitionCandidate{
			name:     name,
			key:      key,
			property: property,
			catalog:  capabilities.Properties[name],
			probed:   probed,
		})
	}
	return candidates
}

// readDefinitionSettingsSnapshot is readDefinitionSettings with a
// default-address device query injected.
func readDefinitionSettingsSnapshot(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities, query definitionQuery) []deviceSettingValue {
	if device == nil || query == nil {
		return nil
	}
	return readDefinitionSettingsSnapshotCandidates(device, scope, capabilities, definitionCandidates(device, scope, capabilities), func(address, class, op byte, request []byte) ([]byte, error) {
		if address != 0 {
			return nil, fmt.Errorf("%w: address %d requires addressed query", propdefs.ErrUnsupported, address)
		}
		return query(class, op, request)
	})
}

// readDefinitionSettingsSnapshotWithAddress is readDefinitionSettings with an
// address-aware device query injected, enabling multi-address (1..4) and
// camera class 0x26 definitions.
func readDefinitionSettingsSnapshotWithAddress(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities, query definitionAddressQuery) []deviceSettingValue {
	if device == nil || query == nil {
		return nil
	}
	return readDefinitionSettingsSnapshotCandidates(device, scope, capabilities, definitionCandidatesAll(device, scope, capabilities), query)
}

func readDefinitionSettingsSnapshotCandidates(device *jabra_DeviceInfo, scope settingScope, capabilities *modelcatalog.Capabilities, candidates []definitionCandidate, query definitionAddressQuery) []deviceSettingValue {
	if device == nil || query == nil || len(candidates) == 0 {
		return nil
	}
	// One query per distinct (address, class, op, request) per snapshot. Only
	// fresh device failures count towards the stop.
	type result struct {
		payload []byte
		err     error
	}
	cache := map[definitionReadKey]result{}
	failures := 0
	cached := propdefs.AddressedQuerierFunc(func(address, class, op byte, request []byte) ([]byte, error) {
		key := definitionReadKey{address, class, op, string(request)}
		answer, found := cache[key]
		if !found {
			answer.payload, answer.err = query(address, class, op, request)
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
	for _, candidate := range candidates {
		if failures >= definitionSnapshotFailures || time.Since(start) > definitionSnapshotBudget {
			break
		}
		value, err := propdefs.Read(cached, candidate.property)
		if err != nil {
			continue
		}
		if row, ok := definitionSettingRowForCandidate(device, scope, candidate, capabilities, value); ok {
			rows = append(rows, row)
		}
	}
	return rows
}

func catalogBooleanChoicesValid(possibleValues []string) bool {
	if len(possibleValues) == 0 {
		return true
	}
	on, off := false, false
	for _, value := range possibleValues {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true":
			on = true
		case "false":
			off = true
		default:
			return false
		}
	}
	return on && off
}

func catalogEnumChoicesValid(property propdefs.Property, possibleValues []string) ([]settingChoice, bool) {
	all := make([]settingChoice, 0, len(property.ValueType.Enum))
	known := make(map[string]struct{}, len(property.ValueType.Enum))
	for _, name := range property.EnumValues() {
		all = append(all, settingChoice{Name: name, CatalogValue: name})
		known[strings.ToLower(strings.TrimSpace(name))] = struct{}{}
	}
	if len(possibleValues) == 0 {
		return all, false
	}
	for _, value := range possibleValues {
		if _, ok := known[strings.ToLower(strings.TrimSpace(value))]; !ok {
			return choicesAllowedByCatalog(all, possibleValues), false
		}
	}
	filtered := choicesAllowedByCatalog(all, possibleValues)
	return filtered, len(filtered) > 0
}

func catalogIntegerChoices(property propdefs.Property, possibleValues []string) ([]int64, bool) {
	if len(possibleValues) == 0 {
		return nil, false
	}
	minVal, maxVal, hasBounds := property.IntBounds()
	seen := make(map[int64]struct{}, len(possibleValues))
	values := make([]int64, 0, len(possibleValues))
	for _, raw := range possibleValues {
		parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return nil, false
		}
		if hasBounds && (parsed < minVal || parsed > maxVal) {
			return nil, false
		}
		if _, dup := seen[parsed]; !dup {
			seen[parsed] = struct{}{}
			values = append(values, parsed)
		}
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	return values, len(values) > 0
}

func definitionWriteDecision(device *jabra_DeviceInfo, scope settingScope, candidate definitionCandidate, capabilities *modelcatalog.Capabilities, opts propdefs.WriteOptions) (writable bool, reason string) {
	if candidate.probed {
		return false, definitionProbeReadOnlyReason
	}
	if !catalogAllowsSettingWrite(candidate.catalog) {
		return false, "Jabra's model data marks this control read-only."
	}
	if candidate.catalog.SpecialHandling != "" {
		return false, definitionReadOnlyReason
	}
	if propdefs.WriteEligibleWithOptions(candidate.property, opts) != nil {
		return false, definitionReadOnlyReason
	}
	if !exactSettingProfile(capabilities) {
		return false, definitionExactFirmwareReason
	}
	if scope == settingScopeDongle || (device != nil && device.isDongle) {
		if !dongleSettingsWriteAllowed(device) || capabilities.PID != device.productID || capabilities.Firmware != device.firmwareVersion {
			return false, definitionDongleReadOnlyReason
		}
	}
	return true, ""
}

// definitionSettingRow presents a catalog-backed definition value with the
// existing row kinds: booleans as on/off rows, enums and catalog-enumerated
// integers as choices, and bounded/unbounded range integers as numeric text.
func definitionSettingRow(device *jabra_DeviceInfo, scope settingScope, key string, property propdefs.Property, catalog modelcatalog.Property, capabilities *modelcatalog.Capabilities, value any) (deviceSettingValue, bool) {
	return definitionSettingRowForCandidate(device, scope, definitionCandidate{
		name:     property.Name,
		key:      key,
		property: property,
		catalog:  catalog,
	}, capabilities, value)
}

func definitionSettingRowForCandidate(device *jabra_DeviceInfo, scope settingScope, candidate definitionCandidate, capabilities *modelcatalog.Capabilities, value any) (deviceSettingValue, bool) {
	property := candidate.property
	catalog := candidate.catalog
	key := candidate.key
	first, _ := propdefs.FirstQuery(property)
	if !propdefs.Sensitive(property.Name) {
		history.RegisterSettings(definitionSettingKey(property.Name))
	}

	label := definitionSettingLabelForCatalog(capabilities, catalog, property.Name)
	var metadata settingCatalogMetadata
	provenance := settingProvenance{Sources: settingSourceDeviceRead | settingSourceDefinition}
	if !candidate.probed {
		metadata = bindSettingCatalogMetadata(device, key, first.Address, catalog, capabilities)
		provenance.Sources |= settingSourceCatalog
		if exactSettingProfile(capabilities) {
			provenance.Sources |= settingSourceExactProfile
		}
	}
	expectedFirmware := ""
	if !candidate.probed && exactSettingProfile(capabilities) {
		expectedFirmware = capabilities.Firmware
	}
	names := []string{property.Name}

	switch property.Kind() {
	case propdefs.KindBool:
		on, ok := propdefs.AsBool(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		writable, reason := definitionWriteDecision(device, scope, candidate, capabilities, propdefs.WriteOptions{})
		if writable && !catalogBooleanChoicesValid(catalog.PossibleValues) {
			writable = false
			reason = "Jabra's model data does not describe this control as on/off."
		}
		provenance.Reason = reason
		return deviceSettingValue{Boolean: &boolSettingValue{
			Catalog: metadata, Provenance: provenance, Value: on, Editable: writable,
			Definition: boolSettingDefinition{
				Key: key, Label: label, Scope: scope,
				Class: first.Class, Op: first.Op, Destination: first.Address,
				CatalogProperties: names, Writable: writable,
				RequireExactProfile: true, ExpectedFirmware: expectedFirmware,
			},
		}}, true

	case propdefs.KindEnum:
		text, ok := propdefs.AsString(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		choices, allValid := catalogEnumChoicesValid(property, catalog.PossibleValues)
		writable, reason := definitionWriteDecision(device, scope, candidate, capabilities, propdefs.WriteOptions{})
		if writable && !allValid {
			writable = false
			reason = definitionReadOnlyReason
		}
		row := choiceSettingValue{
			Catalog: metadata, Provenance: provenance, ChoiceIndex: -1,
			Definition: choiceSettingDefinition{
				Key: key, Label: label, Scope: scope,
				Class: first.Class, Op: first.Op, Destination: first.Address,
				CatalogProperties: names, ExpectedFirmware: expectedFirmware,
			},
		}
		for index := range choices {
			choices[index].Raw = byte(index)
			if choices[index].Name == text {
				row.ChoiceIndex, row.Raw = index, byte(index)
			}
		}
		row.Definition.Choices = choices
		if row.ChoiceIndex < 0 {
			writable = false
			row.FallbackName = text
			reason = "The device reports a value Jabra's model data does not list for this firmware."
		}
		row.Definition.Writable = writable
		row.Editable = writable
		row.Provenance.Reason = reason
		return deviceSettingValue{Choice: &row}, true

	case propdefs.KindInteger:
		number, ok := propdefs.AsInt(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		if len(catalog.PossibleValues) > 0 {
			allowedInts, validChoices := catalogIntegerChoices(property, catalog.PossibleValues)
			if validChoices {
				opts := propdefs.WriteOptions{AllowedIntegers: allowedInts}
				writable, reason := definitionWriteDecision(device, scope, candidate, capabilities, opts)
				choices := make([]settingChoice, 0, len(allowedInts))
				choiceIndex := -1
				for i, v := range allowedInts {
					s := strconv.FormatInt(v, 10)
					choices = append(choices, settingChoice{Name: s, Raw: byte(i), CatalogValue: s})
					if v == number {
						choiceIndex = i
					}
				}
				row := choiceSettingValue{
					Catalog: metadata, Provenance: provenance, ChoiceIndex: choiceIndex,
					Definition: choiceSettingDefinition{
						Key: key, Label: label, Scope: scope,
						Class: first.Class, Op: first.Op, Destination: first.Address,
						Choices: choices, CatalogProperties: names, ExpectedFirmware: expectedFirmware,
					},
				}
				if choiceIndex >= 0 {
					row.Raw = byte(choiceIndex)
				} else {
					writable = false
					row.FallbackName = strconv.FormatInt(number, 10)
					reason = "The device reports a value Jabra's model data does not list for this firmware."
				}
				row.Definition.Writable = writable
				row.Editable = writable
				row.Provenance.Reason = reason
				return deviceSettingValue{Choice: &row}, true
			}
			// Malformed catalog PossibleValues: keep read-only numeric text row.
			provenance.Reason = definitionReadOnlyReason
			minVal, maxVal, hasBounds := property.IntBounds()
			return deviceSettingValue{Text: &textSettingValue{
				Catalog: metadata, Provenance: provenance, Value: strconv.FormatInt(number, 10),
				Definition: textSettingDefinition{
					Key: key, Label: label, Scope: scope,
					Class: first.Class, Op: first.Op, Destination: first.Address,
					CatalogProperties: names, Numeric: true, HasBounds: hasBounds, Min: minVal, Max: maxVal, MaxBytes: 12,
				},
			}}, true
		}

		minVal, maxVal, hasBounds := property.IntBounds()
		writable, reason := definitionWriteDecision(device, scope, candidate, capabilities, propdefs.WriteOptions{})
		if writable && (!hasBounds || number < minVal || number > maxVal) {
			writable = false
			if hasBounds {
				reason = "The device reports a value outside the supported range."
			} else {
				reason = definitionReadOnlyReason
			}
		}
		provenance.Reason = reason
		return deviceSettingValue{Text: &textSettingValue{
			Catalog: metadata, Provenance: provenance, Value: strconv.FormatInt(number, 10), Editable: writable,
			Definition: textSettingDefinition{
				Key: key, Label: label, Scope: scope,
				Class: first.Class, Op: first.Op, Destination: first.Address,
				CatalogProperties: names, Writable: writable, ExpectedFirmware: expectedFirmware,
				Numeric: true, HasBounds: hasBounds, Min: minVal, Max: maxVal, MaxBytes: 12,
			},
		}}, true
	}
	return deviceSettingValue{}, false
}

// isDefinitionSetting reports whether a row was produced by internal/propdefs.
func isDefinitionSetting(setting deviceSettingValue) bool {
	if setting.Boolean != nil {
		return setting.Boolean.Provenance.Sources&settingSourceDefinition != 0
	}
	if setting.Choice != nil {
		return setting.Choice.Provenance.Sources&settingSourceDefinition != 0
	}
	if setting.Text != nil {
		return setting.Text.Provenance.Sources&settingSourceDefinition != 0
	}
	return false
}

func definitionRowMetadata(setting deviceSettingValue) (propName string, scope settingScope, destination byte, expectedFirmware string, writable bool, ok bool) {
	switch {
	case setting.Boolean != nil:
		if len(setting.Boolean.Definition.CatalogProperties) == 0 {
			return "", 0, 0, "", false, false
		}
		return setting.Boolean.Definition.CatalogProperties[0], setting.Boolean.Definition.Scope, setting.Boolean.Definition.Destination, setting.Boolean.Definition.ExpectedFirmware, setting.Boolean.Definition.Writable, true
	case setting.Choice != nil:
		if len(setting.Choice.Definition.CatalogProperties) == 0 {
			return "", 0, 0, "", false, false
		}
		return setting.Choice.Definition.CatalogProperties[0], setting.Choice.Definition.Scope, setting.Choice.Definition.Destination, setting.Choice.Definition.ExpectedFirmware, setting.Choice.Definition.Writable, true
	case setting.Text != nil:
		if len(setting.Text.Definition.CatalogProperties) == 0 {
			return "", 0, 0, "", false, false
		}
		return setting.Text.Definition.CatalogProperties[0], setting.Text.Definition.Scope, setting.Text.Definition.Destination, setting.Text.Definition.ExpectedFirmware, setting.Text.Definition.Writable, true
	default:
		return "", 0, 0, "", false, false
	}
}

func writeNextDefinitionSetting(device *jabra_DeviceInfo, setting deviceSettingValue) error {
	if setting.Boolean != nil {
		_, _, err := applyDefinitionSettingFromText(device, setting, onOff(!setting.Boolean.Value))
		return err
	}
	if setting.Choice != nil {
		index, err := nextChoiceIndex(*setting.Choice)
		if err != nil {
			return err
		}
		_, _, err = applyDefinitionSettingFromText(device, setting, setting.Choice.Definition.Choices[index].Name)
		return err
	}
	if setting.Text != nil {
		return fmt.Errorf("use the settings command to edit %s", setting.Text.Definition.Key)
	}
	return errors.New("invalid setting")
}

func applyDefinitionSettingFromText(device *jabra_DeviceInfo, setting deviceSettingValue, textValue string) (string, bool, error) {
	key := setting.key()
	propName, scope, destination, expectedFirmware, defWritable, ok := definitionRowMetadata(setting)
	if !ok {
		return "", false, fmt.Errorf("setting %s is read-only: %w", key, ErrNotSupported)
	}
	if !setting.editable() || !defWritable {
		return "", false, fmt.Errorf("setting %s is read-only: %w", key, ErrNotSupported)
	}
	property, ok := propdefs.Lookup(propName)
	if !ok {
		return "", false, fmt.Errorf("setting %s has no property definition: %w", key, ErrNotSupported)
	}

	var (
		typedValue  any
		displayName string
		writeOpts   propdefs.WriteOptions
	)
	switch {
	case setting.Boolean != nil:
		wanted, err := parseOnOff(textValue)
		if err != nil {
			return "", false, err
		}
		displayName = strings.ToLower(onOff(wanted))
		if setting.Boolean.Value == wanted {
			return displayName, false, nil
		}
		typedValue = wanted

	case setting.Choice != nil:
		choiceIndex, found := findChoiceIndex(setting.Choice.Definition, textValue)
		if !found {
			return "", false, fmt.Errorf("invalid value %q for %s; choices: %s", textValue, key, choiceNames(setting.Choice.Definition.Choices))
		}
		choice := setting.Choice.Definition.Choices[choiceIndex]
		displayName = choice.Name
		if setting.Choice.ChoiceIndex == choiceIndex {
			return displayName, false, nil
		}
		rawVal := choice.CatalogValue
		if rawVal == "" {
			rawVal = choice.Name
		}
		switch property.Kind() {
		case propdefs.KindEnum:
			typedValue = rawVal
		case propdefs.KindInteger:
			parsed, err := strconv.ParseInt(strings.TrimSpace(rawVal), 10, 64)
			if err != nil {
				return "", false, fmt.Errorf("invalid integer choice %q for %s", rawVal, key)
			}
			allowed := make([]int64, 0, len(setting.Choice.Definition.Choices))
			for _, c := range setting.Choice.Definition.Choices {
				cv := c.CatalogValue
				if cv == "" {
					cv = c.Name
				}
				v, err := strconv.ParseInt(strings.TrimSpace(cv), 10, 64)
				if err != nil {
					return "", false, fmt.Errorf("setting %s has invalid integer choices: %w", key, ErrNotSupported)
				}
				allowed = append(allowed, v)
			}
			writeOpts.AllowedIntegers = allowed
			typedValue = parsed
		default:
			return "", false, fmt.Errorf("setting %s is read-only: %w", key, ErrNotSupported)
		}

	case setting.Text != nil:
		if !setting.Text.Definition.Numeric {
			return "", false, fmt.Errorf("setting %s is read-only: %w", key, ErrNotSupported)
		}
		trimmed := strings.TrimSpace(textValue)
		parsed, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return "", false, fmt.Errorf("invalid integer %q for %s", textValue, key)
		}
		if setting.Text.Definition.HasBounds && (parsed < setting.Text.Definition.Min || parsed > setting.Text.Definition.Max) {
			return "", false, fmt.Errorf("value %d for %s is outside %d..%d", parsed, key, setting.Text.Definition.Min, setting.Text.Definition.Max)
		}
		displayName = strconv.FormatInt(parsed, 10)
		if setting.Text.Value == displayName {
			return displayName, false, nil
		}
		typedValue = parsed

	default:
		return "", false, fmt.Errorf("invalid setting %s", key)
	}

	if err := setDefinitionSetting(device, scope, key, destination, expectedFirmware, property, typedValue, writeOpts); err != nil {
		return "", false, err
	}
	return displayName, true, nil
}

// setDefinitionSetting re-verifies all dynamic-write safety gates, reads the
// current register value, sends the single GNP write command, immediately
// reads back and verifies the new value, and records full write evidence.
func setDefinitionSetting(device *jabra_DeviceInfo, scope settingScope, key string, destination byte, expectedFirmware string, property propdefs.Property, value any, opts propdefs.WriteOptions) error {
	if device == nil {
		return errors.New("no device selected")
	}
	if scope == settingScopeDongle || device.isDongle {
		if !dongleSettingsWriteAllowed(device) {
			return fmt.Errorf("changing %s is not enabled on this dongle: %w", key, ErrNotSupported)
		}
	}
	if expectedFirmware == "" {
		return errors.New("device firmware profile is unavailable; reopen Settings")
	}
	if err := propdefs.WriteEligibleWithOptions(property, opts); err != nil {
		return fmt.Errorf("setting %s is read-only: %w", key, ErrNotSupported)
	}
	normalized, err := propdefs.ValidateValue(property, value, opts)
	if err != nil {
		return fmt.Errorf("invalid value for %s: %w", key, err)
	}
	first, ok := propdefs.FirstQuery(property)
	if !ok || !definitionCandidateAllowedForScope(device, scope, first) || first.Address != destination {
		return fmt.Errorf("setting %s is not permitted on this device scope: %w", key, ErrNotSupported)
	}
	history.RegisterSettings(definitionSettingKey(property.Name))

	release, err := beginSettingTransaction()
	if err != nil {
		return err
	}
	defer release()

	return definitionWriteIO(device, key, destination, expectedFirmware, func(io definitionIO) error {
		// Always verify live read before sending any write command.
		if _, err := propdefs.Read(io, property); err != nil {
			return fmt.Errorf("read %s before write: %w", key, err)
		}
		// Plan the write command (executing any safe RMW gnpRead on the same held handle).
		cmd, err := propdefs.PlanWrite(io, property, normalized, opts)
		if err != nil {
			return fmt.Errorf("encode %s: %w", key, err)
		}
		op := startSettingWriteEvidence(device, key)
		writeErr := io.WriteCommand(cmd.Address, cmd.Class, cmd.Op, cmd.Payload)
		recordSettingEvidence(device, key, op, "setting-ack", writeErr)
		if writeErr != nil {
			return fmt.Errorf("write %s: %w", key, writeErr)
		}

		readBack, err := propdefs.Read(io, property)
		if err == nil {
			err = io.VerifyReadback()
		}
		if err != nil {
			recordSettingEvidence(device, key, op, "setting-readback", err)
			return fmt.Errorf("verify %s: %w", key, err)
		}
		if !propdefs.ValuesEqual(readBack, normalized) {
			recordSettingEvidence(device, key, op, "setting-readback", errors.New("setting readback mismatch"))
			return fmt.Errorf("verify %s: wrote %v but read %v", key, normalized, readBack)
		}
		recordSettingEvidence(device, key, op, "setting-readback", nil)
		return nil
	})
}

type heldDefinitionIO struct {
	device           *jabra_DeviceInfo
	key              string
	override         byte
	expectedFirmware string
	h                *hidrawConn
	defaultDest      byte
	checkFirmware    bool
}

func (io *heldDefinitionIO) Query(class, op byte, request []byte) ([]byte, error) {
	return io.QueryAddress(0, class, op, request)
}

func (io *heldDefinitionIO) QueryAddress(address, class, op byte, request []byte) ([]byte, error) {
	dest := settingDestination(address, io.defaultDest)
	return gnpQueryPayloadWithDataTimeout(io.h, dest, nextSeq(), class, op, request, gnpQueryTimeout(dest))
}

func (io *heldDefinitionIO) WriteCommand(address, class, op byte, payload []byte) error {
	if err := currentSettingDevice(io.device); err != nil {
		return err
	}
	dest := settingDestination(address, io.defaultDest)
	return gnpCommand(io.h, dest, nextSeq(), class, op, payload)
}

func (io *heldDefinitionIO) VerifyReadback() error {
	if err := currentSettingDevice(io.device); err != nil {
		return err
	}
	if err := verifySettingPart(io.device, io.key, io.override, io.h); err != nil {
		return err
	}
	if err := checkExactDongleHandle(io.device, io.h); err != nil {
		return err
	}
	if io.checkFirmware {
		if err := checkSettingFirmware(io.expectedFirmware, func() ([]byte, error) {
			return gnpQueryPayloadWithDataTimeout(io.h, io.defaultDest, nextSeq(), gnpClassDevInfo, gnpOpFirmwareVer, nil, 900*time.Millisecond)
		}); err != nil {
			return err
		}
	}
	return nil
}

func realDefinitionWriteIO(device *jabra_DeviceInfo, key string, override byte, expectedFirmware string, action func(definitionIO) error) error {
	if expectedFirmware == "" {
		return errors.New("device firmware profile is unavailable; reopen Settings")
	}
	if err := currentSettingDevice(device); err != nil {
		return err
	}
	if err := checkExactDongleBeforeOpen(device); err != nil {
		return err
	}
	h, destination, err := settingPartTransport(device, key, override)
	if err != nil {
		return err
	}
	defer h.close()
	if err := currentSettingDevice(device); err != nil {
		return err
	}
	if err := verifySettingPart(device, key, override, h); err != nil {
		return err
	}
	if err := checkExactDongleHandle(device, h); err != nil {
		return err
	}
	// For default-address targets (or control-part headset), verify the main
	// device's firmware version on the held handle before writing. Sub-chip
	// addresses (e.g. camera video chip 2, controller 3, docked headset 4) may
	// have their own sub-chip firmware or no 02/03 responder, so check main
	// device firmware on the device's default destination instead.
	defaultDest := destination
	checkFW := true
	if override != 0 {
		switch {
		case len(controlPartPlans(device)) > 0:
			// Control-part identity is verified by verifySettingPart above.
			checkFW = false
		case device.isDongle:
			defaultDest = gnpSrcDongle
		case device.deviceConnection == deviceConnectionType_BT:
			defaultDest = 4
		case device.gnpDestinationKnown:
			defaultDest = device.gnpDestination
		default:
			defaultDest = gnpSrcHost
		}
	}
	if checkFW {
		if err := checkSettingFirmware(expectedFirmware, func() ([]byte, error) {
			return gnpQueryPayloadWithDataTimeout(h, defaultDest, nextSeq(), gnpClassDevInfo, gnpOpFirmwareVer, nil, 900*time.Millisecond)
		}); err != nil {
			return err
		}
	}
	return action(&heldDefinitionIO{
		device:           device,
		key:              key,
		override:         override,
		expectedFirmware: expectedFirmware,
		h:                h,
		defaultDest:      defaultDest,
		checkFirmware:    checkFW,
	})
}
