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

// Catalog properties without a hand-written definition are read and written
// (with immediate live readback verification, config-mode wrapping when
// required, and multi-command support for camera room defaults) through
// Jabra's published property definitions (internal/propdefs).
const (
	definitionReadOnlyReason = "Read through Jabra's published property definitions; Jabridge cannot change it yet."
)

// definitionQuery sends one GNP query on the device's default destination and
// returns the reply payload.
type definitionQuery func(class, op byte, request []byte) ([]byte, error)

// definitionAddressQuery sends one GNP query with an optional destination
// address override (0 uses the device's default destination; 1..4 target an
// explicit sub-component address).
type definitionAddressQuery func(address, class, op byte, request []byte) ([]byte, error)

// definitionIO abstracts a held GNP transport used by setDefinitionSetting so
// pre-write read, optional read-modify-write, write command(s), and readback
// verification execute on the same verified handle and stay unit-testable.
type definitionIO interface {
	propdefs.Writer
	VerifyReadback() error
}

// definitionConfigModeIO is an optional extension of definitionIO implemented
// by transports that can run configuration-mode sessions (0x0d/0x11 .. 0x0d/0x12)
// and reconnect before readback verification.
type definitionConfigModeIO interface {
	EnterConfigMode(address byte) error
	EndConfigModeAndReconnect(address byte) error
}

// definitionReadbackReconnectIO is an optional extension of definitionIO that
// rescans and reopens the HID handle between config-mode readback retry attempts.
type definitionReadbackReconnectIO interface {
	ReconnectForReadback() error
}

var (
	definitionReadbackRetrySleep       = time.Sleep
	definitionReadbackNow              = time.Now
	definitionConfigModeReadbackBudget = 55 * time.Second
	definitionConfigModeMaxAttempts    = 60
)

// definitionWriteIO opens a verified transport for a dynamic definition write.
// Tests override this hook to exercise the full write + readback + evidence
// pipeline without physical HID hardware.
var definitionWriteIO = realDefinitionWriteIO

// videoProbePropertyNames is the discovery probe list run for direct USB Video
// devices whose public Jabra V4 schema declares zero properties (for example
// PanaCast 20). Default-address (address 0) properties come before sub-address
// 2 properties so single-endpoint cameras discover all controls without being
// delayed or starved by sub-address timeouts. Supported properties discovered
// live can be read and written through propdefs with immediate readback checks.
var videoProbePropertyNames = []string{
	// Default-address camera controls (e.g. PanaCast 20 on GNP destination 1).
	"runtimeZoomMode",
	"zoomModeInConfigMode",
	"fieldOfViewInConfigMode",
	"powerFrequencyInConfigMode",
	"backgroundEffects",
	"allow4KEnabled",
	"cameraStatus",
	"peopleCount",
	// Sub-address 2 camera controls (e.g. multi-endpoint video bars).
	"hdrEnabled",
	"runtimeZoomMode2",
	"zoomMode2InConfigMode",
	"fieldOfView2InConfigMode",
	"cameraVideoFlicker",
	"cameraTransitionStyle",
	"whiteboardZoomEnabled",
	"intelligentZoomLatency",
	"contrastEnhancementEnabled",
	"imageBrightness",
	"imageContrast",
	"imageSaturation",
	"imageSharpness",
	"autoWhiteBalanceEnabled",
	"whiteBalance",
}

func isGNPNAKError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "GNP NAK:")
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

// activeChoiceDefinitions lists the hand-written choice rows that can appear
// for a device.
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
	switch scope {
	case settingScopeHeadset:
		keys["equalizer"] = true
		keys["voice-language"] = true
		for _, definition := range headsetTextSettingDefinitions {
			keys[definition.Key] = true
		}
	case settingScopeController:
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
// full multi-address 1..4 and camera class 0x26 routing, plus live camera
// discovery for Video devices with an empty catalog).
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
		return first.Address <= 1 && first.Class != 0x26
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
// including explicit GNP address overrides (1..4) and the live discovery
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
	addrFailures := map[byte]int{}
	anySuccess := false
	cached := propdefs.AddressedQuerierFunc(func(address, class, op byte, request []byte) ([]byte, error) {
		key := definitionReadKey{address, class, op, string(request)}
		answer, found := cache[key]
		if !found {
			answer.payload, answer.err = query(address, class, op, request)
			cache[key] = answer
			if answer.err != nil {
				// Clean GNP NAKs mean the device answered and does not support
				// this optional property; only transport/timeout errors count
				// toward skipping that address or aborting a hung scan.
				if !isGNPNAKError(answer.err) {
					addrFailures[address]++
				}
			} else {
				addrFailures[address] = 0
				anySuccess = true
			}
		}
		return answer.payload, answer.err
	})

	start := time.Now()
	var rows []deviceSettingValue
	for _, candidate := range candidates {
		if time.Since(start) > definitionSnapshotBudget {
			break
		}
		if !anySuccess && addrFailures[0] >= definitionSnapshotFailures {
			break
		}
		addr := byte(0)
		if first, ok := propdefs.FirstQuery(candidate.property); ok {
			addr = first.Address
		}
		limit := definitionSnapshotFailures
		if candidate.probed && addr != 0 {
			limit = 1
		}
		if addrFailures[addr] >= limit {
			continue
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
		return all, len(all) > 0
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
	if !candidate.probed {
		if !catalogAllowsSettingWrite(candidate.catalog) {
			return false, "Jabra's model data marks this control read-only."
		}
		if candidate.catalog.SpecialHandling != "" {
			return false, definitionReadOnlyReason
		}
	}
	if err := propdefs.WriteEligibleWithOptions(candidate.property, opts); err != nil {
		return false, definitionReadOnlyReason
	}
	return true, ""
}

// definitionSettingRowForCandidate presents a definition value with the
// existing row kinds: booleans as on/off rows, enums and catalog-enumerated
// integers as choices, and range integers or strings as text rows.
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
	configHelp := ""
	if property.NeedsConfigMode {
		configHelp = "Changing this may restart the device."
	}

	switch property.Kind() {
	case propdefs.KindBool:
		on, ok := propdefs.AsBool(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		writable, reason := definitionWriteDecision(device, scope, candidate, capabilities, propdefs.WriteOptions{})
		if writable && !candidate.probed && !catalogBooleanChoicesValid(catalog.PossibleValues) {
			writable = false
			reason = "Jabra's model data does not describe this control as on/off."
		}
		provenance.Reason = reason
		return deviceSettingValue{Boolean: &boolSettingValue{
			Catalog: metadata, Provenance: provenance, Value: on, Editable: writable,
			Definition: boolSettingDefinition{
				Key: key, Label: label, Help: configHelp, Scope: scope,
				Class: first.Class, Op: first.Op, Destination: first.Address,
				CatalogProperties: names, Writable: writable,
				NeedsConfigMode: property.NeedsConfigMode, ExpectedFirmware: expectedFirmware,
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
				Key: key, Label: label, Help: configHelp, Scope: scope,
				Class: first.Class, Op: first.Op, Destination: first.Address,
				CatalogProperties: names, NeedsConfigMode: property.NeedsConfigMode, ExpectedFirmware: expectedFirmware,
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
						Key: key, Label: label, Help: configHelp, Scope: scope,
						Class: first.Class, Op: first.Op, Destination: first.Address,
						Choices: choices, CatalogProperties: names,
						NeedsConfigMode: property.NeedsConfigMode, ExpectedFirmware: expectedFirmware,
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
			if !hasBounds {
				minVal, maxVal, hasBounds = property.WireIntBounds()
			}
			return deviceSettingValue{Text: &textSettingValue{
				Catalog: metadata, Provenance: provenance, Value: strconv.FormatInt(number, 10),
				Definition: textSettingDefinition{
					Key: key, Label: label, Help: configHelp, Scope: scope,
					Class: first.Class, Op: first.Op, Destination: first.Address,
					CatalogProperties: names, NeedsConfigMode: property.NeedsConfigMode,
					Numeric: true, HasBounds: hasBounds, Min: minVal, Max: maxVal, MaxBytes: 12,
				},
			}}, true
		}

		minVal, maxVal, hasSchemaBounds := property.IntBounds()
		opts := propdefs.WriteOptions{AllowWireIntBounds: !hasSchemaBounds}
		hasBounds := hasSchemaBounds
		if !hasBounds {
			minVal, maxVal, hasBounds = property.WireIntBounds()
		}
		writable, reason := definitionWriteDecision(device, scope, candidate, capabilities, opts)
		if writable && hasBounds && (number < minVal || number > maxVal) {
			writable = false
			reason = "The device reports a value outside the supported range."
		}
		provenance.Reason = reason
		return deviceSettingValue{Text: &textSettingValue{
			Catalog: metadata, Provenance: provenance, Value: strconv.FormatInt(number, 10), Editable: writable,
			Definition: textSettingDefinition{
				Key: key, Label: label, Help: configHelp, Scope: scope,
				Class: first.Class, Op: first.Op, Destination: first.Address,
				CatalogProperties: names, Writable: writable, NeedsConfigMode: property.NeedsConfigMode,
				ExpectedFirmware: expectedFirmware,
				Numeric:          true, HasBounds: hasBounds, Min: minVal, Max: maxVal, MaxBytes: 12,
			},
		}}, true

	case propdefs.KindString:
		text, ok := propdefs.AsString(value)
		if !ok {
			return deviceSettingValue{}, false
		}
		minLen, maxLen := property.StringBounds()
		writable, reason := definitionWriteDecision(device, scope, candidate, capabilities, propdefs.WriteOptions{})
		provenance.Reason = reason
		return deviceSettingValue{Text: &textSettingValue{
			Catalog: metadata, Provenance: provenance, Value: text, Editable: writable,
			Definition: textSettingDefinition{
				Key: key, Label: label, Help: configHelp, Scope: scope,
				Class: first.Class, Op: first.Op, Destination: first.Address,
				CatalogProperties: names, Writable: writable, NeedsConfigMode: property.NeedsConfigMode,
				ExpectedFirmware: expectedFirmware, MaxBytes: maxLen, AllowEmpty: minLen == 0,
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
		if setting.Text.Definition.Numeric {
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
			_, _, hasSchemaBounds := property.IntBounds()
			writeOpts.AllowWireIntBounds = !hasSchemaBounds
			typedValue = parsed
		} else if property.Kind() == propdefs.KindString {
			trimmed := strings.TrimSpace(textValue)
			displayName = trimmed
			if setting.Text.Value == displayName {
				return displayName, false, nil
			}
			typedValue = trimmed
		} else {
			return "", false, fmt.Errorf("setting %s is read-only: %w", key, ErrNotSupported)
		}

	default:
		return "", false, fmt.Errorf("invalid setting %s", key)
	}

	if err := setDefinitionSetting(device, scope, key, destination, expectedFirmware, property, typedValue, writeOpts); err != nil {
		return "", false, err
	}
	return displayName, true, nil
}

// setDefinitionSetting re-verifies dynamic-write eligibility, reads the current
// register value, runs configuration mode (0x0d/0x11 .. 0x0d/0x12) when needed,
// sends the planned GNP write command(s), reads back and verifies the new value,
// and records full write evidence.
func setDefinitionSetting(device *jabra_DeviceInfo, scope settingScope, key string, destination byte, expectedFirmware string, property propdefs.Property, value any, opts propdefs.WriteOptions) error {
	if device == nil {
		return errors.New("no device selected")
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
		// Plan all write commands (executing any safe RMW gnpRead on the same held handle).
		cmds, err := propdefs.PlanWriteAll(io, property, normalized, opts)
		if err != nil {
			return fmt.Errorf("encode %s: %w", key, err)
		}
		var cm definitionConfigModeIO
		if property.NeedsConfigMode {
			var supported bool
			cm, supported = io.(definitionConfigModeIO)
			if !supported {
				return fmt.Errorf("setting %s needs configuration mode: %w", key, ErrNotSupported)
			}
			// getRebootPermission (0x0d/0x11) and rebootDirect (0x0d/0x12) in
			// properties.json target the device's default management address (0),
			// which maps to the main host (or controller part when scoped there).
			if err := cm.EnterConfigMode(0); err != nil {
				return fmt.Errorf("enter configuration mode for %s: %w", key, err)
			}
		}
		op := startSettingWriteEvidence(device, key)
		var writeErr error
		for _, cmd := range cmds {
			if err := io.WriteCommand(cmd.Address, cmd.Class, cmd.Op, cmd.Payload); err != nil {
				writeErr = err
				break
			}
		}
		recordSettingEvidence(device, key, op, "setting-ack", writeErr)
		retryStart := definitionReadbackNow()
		if cm != nil {
			endErr := cm.EndConfigModeAndReconnect(0)
			if writeErr != nil {
				return fmt.Errorf("write %s: %w", key, writeErr)
			}
			if endErr != nil {
				recordSettingEvidence(device, key, op, "setting-readback", endErr)
				return fmt.Errorf("end configuration mode for %s: %w", key, endErr)
			}
		} else if writeErr != nil {
			return fmt.Errorf("write %s: %w", key, writeErr)
		}

		var readBack any
		var readErr error
		for attempt := 0; ; attempt++ {
			if attempt > 0 {
				if reconnector, ok := io.(definitionReadbackReconnectIO); ok {
					if reconnErr := reconnector.ReconnectForReadback(); reconnErr != nil {
						readErr = reconnErr
						if !property.NeedsConfigMode || attempt+1 >= definitionConfigModeMaxAttempts || definitionReadbackNow().Sub(retryStart) >= definitionConfigModeReadbackBudget {
							break
						}
						definitionReadbackRetrySleep(time.Second)
						continue
					}
				}
			}
			readBack, readErr = propdefs.Read(io, property)
			if readErr == nil {
				readErr = io.VerifyReadback()
			}
			if readErr == nil {
				break
			}
			if !property.NeedsConfigMode || attempt+1 >= definitionConfigModeMaxAttempts || definitionReadbackNow().Sub(retryStart) >= definitionConfigModeReadbackBudget {
				break
			}
			definitionReadbackRetrySleep(time.Second)
		}
		if readErr != nil {
			recordSettingEvidence(device, key, op, "setting-readback", readErr)
			return fmt.Errorf("verify %s: %w", key, readErr)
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
	controlOwner     *controlPermit
	defaultDest      byte
	checkFirmware    bool
}

func (io *heldDefinitionIO) releaseControlOwner() {
	if io.controlOwner != nil {
		io.controlOwner.release()
		io.controlOwner = nil
	}
}

func (io *heldDefinitionIO) closeHandle() {
	if io.h != nil {
		io.h.close()
		io.h = nil
	}
	io.releaseControlOwner()
}

func (io *heldDefinitionIO) Query(class, op byte, request []byte) ([]byte, error) {
	return io.QueryAddress(0, class, op, request)
}

func (io *heldDefinitionIO) QueryAddress(address, class, op byte, request []byte) ([]byte, error) {
	if io.h == nil {
		if err := io.reopen(); err != nil {
			return nil, err
		}
	}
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

func (io *heldDefinitionIO) EnterConfigMode(address byte) error {
	if err := currentSettingDevice(io.device); err != nil {
		return err
	}
	if exactDongleSettingProfile(io.device) {
		// Release any shared control-gate permit held by io.h before acquiring
		// exclusive port ownership so link390ControlGate never self-deadlocks.
		io.closeHandle()
		owner, err := acquireLink390GateForConfigMode(io.device, true)
		if err != nil {
			return err
		}
		h, err := openHidrawWithPermit(io.device.hidrawPath, owner)
		if err != nil {
			owner.release()
			return err
		}
		if err := checkExactDongleHandle(io.device, h); err != nil {
			h.close()
			owner.release()
			return err
		}
		io.h = h
		io.controlOwner = owner
	}
	dest := settingDestination(address, io.defaultDest)
	if err := enterConfigMode(io.h, dest); err != nil {
		if io.controlOwner != nil {
			io.closeHandle()
		}
		return err
	}
	return nil
}

func (io *heldDefinitionIO) EndConfigModeAndReconnect(address byte) error {
	dest := settingDestination(address, io.defaultDest)
	endErr := endConfigMode(io.h, dest)
	io.closeHandle()
	if endErr != nil && !isConfigModeExitDisconnect(endErr) {
		return endErr
	}
	// Best-effort initial readiness check; slow-rebooting cameras (e.g. PanaCast 20)
	// may stay detached or unresponsive longer and are recovered by the shared
	// config-mode readback deadline loop via ReconnectForReadback.
	_ = waitForSettingsDeviceReady(io.device, 12*time.Second)
	_ = io.reopen()
	return nil
}

func (io *heldDefinitionIO) ReconnectForReadback() error {
	io.closeHandle()
	scanAndAttachDevices()
	return io.reopen()
}

func (io *heldDefinitionIO) reopen() error {
	io.closeHandle()
	candidate := reconnectedSettingsDevice(io.device)
	if candidate == nil {
		return errors.New("device did not reconnect after configuration change")
	}
	h, destination, err := settingPartTransport(candidate, io.key, io.override)
	if err != nil {
		return err
	}
	io.device = candidate
	io.h = h
	if io.override == 0 {
		io.defaultDest = destination
	}
	return nil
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
	if io.checkFirmware && io.expectedFirmware != "" {
		if err := checkSettingFirmware(io.expectedFirmware, func() ([]byte, error) {
			return gnpQueryPayloadWithDataTimeout(io.h, io.defaultDest, nextSeq(), gnpClassDevInfo, gnpOpFirmwareVer, nil, 900*time.Millisecond)
		}); err != nil {
			return err
		}
	}
	return nil
}

func realDefinitionWriteIO(device *jabra_DeviceInfo, key string, override byte, expectedFirmware string, action func(definitionIO) error) error {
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
	io := &heldDefinitionIO{
		device:           device,
		key:              key,
		override:         override,
		expectedFirmware: expectedFirmware,
		h:                h,
		defaultDest:      destination,
		checkFirmware:    expectedFirmware != "",
	}
	defer io.closeHandle()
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
	// device's firmware version on the held handle before writing when an exact
	// firmware profile was matched.
	if override != 0 {
		switch {
		case len(controlPartPlans(device)) > 0:
			io.checkFirmware = false
		case device.isDongle:
			io.defaultDest = gnpSrcDongle
		case device.deviceConnection == deviceConnectionType_BT:
			io.defaultDest = 4
		case device.gnpDestinationKnown:
			io.defaultDest = device.gnpDestination
		default:
			io.defaultDest = gnpSrcHost
		}
	}
	if io.checkFirmware && expectedFirmware != "" {
		if err := checkSettingFirmware(expectedFirmware, func() ([]byte, error) {
			return gnpQueryPayloadWithDataTimeout(h, io.defaultDest, nextSeq(), gnpClassDevInfo, gnpOpFirmwareVer, nil, 900*time.Millisecond)
		}); err != nil {
			return err
		}
	}
	return action(io)
}
