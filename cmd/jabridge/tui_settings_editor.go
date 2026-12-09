package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type settingEditor struct {
	scope           settingScope
	setting         deviceSettingValue
	device          *jabra_DeviceInfo
	parentSelection int
	choices         []string
	choice          int
	text            string
	limit           int
	textMode        bool
	numericMode     bool
	hasBounds       bool
	minValue        int64
	maxValue        int64
	validationErr   string
	gainMode        bool
	gainOffStep     bool
	choiceMoved     bool
	replaceText     bool
	save            func(string) error
}

type settingNumericMeta struct {
	numeric   bool
	hasBounds bool
	min       int64
	max       int64
}

func settingNumericSpec(setting deviceSettingValue) settingNumericMeta {
	if setting.Text != nil && setting.Text.Definition.Numeric {
		def := setting.Text.Definition
		return settingNumericMeta{
			numeric:   true,
			hasBounds: def.HasBounds && def.Min <= def.Max,
			min:       def.Min,
			max:       def.Max,
		}
	}
	if setting.Remote != nil && setting.Remote.Numeric {
		remote := setting.Remote
		return settingNumericMeta{
			numeric:   true,
			hasBounds: remote.HasBounds && remote.Min <= remote.Max,
			min:       int64(remote.Min),
			max:       int64(remote.Max),
		}
	}
	return settingNumericMeta{}
}

// Owned only by the UI event loop. Typed contents are never history events.
var activeSettingEditor *settingEditor

func settingIsText(setting deviceSettingValue) bool {
	return setting.Text != nil || setting.Remote != nil && setting.Remote.Kind == "text"
}

func settingChoices(setting deviceSettingValue) []string {
	if setting.Remote != nil {
		return append([]string(nil), setting.Remote.Choices...)
	}
	if setting.Boolean != nil {
		return []string{"Off", "On"}
	}
	var choices []string
	if setting.Choice != nil {
		for _, choice := range setting.Choice.Definition.Choices {
			choices = append(choices, choice.Name)
		}
	}
	return choices
}

func openSettingEditor(scope settingScope, setting deviceSettingValue, device *jabra_DeviceInfo) error {
	if device == nil || !setting.editable() {
		return errors.New("setting is not editable")
	}
	if setting.Remote != nil && setting.Remote.Target == nil {
		return errors.New("reload settings before editing")
	}
	numericSpec := settingNumericSpec(setting)
	editor := &settingEditor{
		scope:           scope,
		setting:         setting,
		device:          cloneDeviceInfo(device),
		parentSelection: currentSelection,
		choices:         settingChoices(setting),
		text:            setting.valueName(),
		textMode:        settingIsText(setting),
		numericMode:     numericSpec.numeric,
		hasBounds:       numericSpec.hasBounds,
		minValue:        numericSpec.min,
		maxValue:        numericSpec.max,
		replaceText:     true,
	}
	editor.save = func(value string) error {
		if setting.Remote != nil {
			return setIPCSetting(setting, value)
		}
		_, _, err := applyDeviceSettingFromText(device, setting, value)
		return err
	}
	if editor.textMode {
		if !utf8.ValidString(editor.text) || strings.IndexFunc(editor.text, unicode.IsControl) >= 0 {
			return errors.New("device returned non-displayable text; use debug before editing")
		}
		if setting.Text != nil {
			editor.limit = setting.Text.Definition.MaxBytes
		} else {
			editor.limit = setting.Remote.MaxBytes
		}
		if editor.numericMode {
			if editor.limit < 1 {
				editor.limit = 20
			} else if editor.limit > 4096 {
				return errors.New("text length limit is unavailable; use the CLI")
			}
			if editor.hasBounds {
				boundLen := max(len(strconv.FormatInt(editor.minValue, 10)), len(strconv.FormatInt(editor.maxValue, 10)))
				if editor.limit < boundLen {
					editor.limit = boundLen
				}
			}
		} else if editor.limit < 1 || editor.limit > 4096 {
			return errors.New("text length limit is unavailable; use the CLI")
		}
	} else {
		if len(editor.choices) == 0 {
			return errors.New("no allowed values were supplied")
		}
		editor.gainMode = isEqualizerBand(setting.key())
		if editor.gainMode {
			for left, right := 0, len(editor.choices)-1; left < right; left, right = left+1, right-1 {
				editor.choices[left], editor.choices[right] = editor.choices[right], editor.choices[left]
			}
			editor.choice = closestEqualizerChoice(editor.choices, setting.valueName())
		}
		for index, value := range editor.choices {
			if value == setting.valueName() {
				editor.choice = index
				break
			}
		}
		if editor.gainMode {
			editor.gainOffStep = editor.choices[editor.choice] != setting.valueName()
		}
	}
	activeSettingEditor = editor
	setStatus("", false)
	requestUIRedraw()
	return nil
}

func editorRune(event keyEvent) (rune, bool) {
	if event >= keyPasteBase {
		event -= keyPasteBase
	} else if event >= keyRuneBase {
		event -= keyRuneBase
	} else {
		return 0, false
	}
	r := rune(event)
	return r, utf8.ValidRune(r) && !unicode.IsControl(r)
}

func (editor *settingEditor) allowsNegative() bool {
	return !editor.hasBounds || editor.minValue < 0
}

func (editor *settingEditor) acceptsNumericRune(current string, r rune) bool {
	if r >= '0' && r <= '9' {
		return true
	}
	return r == '-' && len(current) == 0 && editor.allowsNegative()
}

func (editor *settingEditor) numericRuneError(current string, r rune) string {
	if r == '-' {
		if !editor.allowsNegative() {
			return fmt.Sprintf("Min is %d (no negative)", editor.minValue)
		}
		return "- only allowed at start"
	}
	if editor.allowsNegative() {
		return "Digits 0-9 or leading -"
	}
	return "Digits 0-9 only"
}

func (editor *settingEditor) numericStepBase() (int64, bool) {
	trimmed := strings.TrimSpace(editor.text)
	if trimmed != "" && trimmed != "-" {
		if value, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return value, true
		} else if errors.Is(err, strconv.ErrRange) {
			return value, true
		}
	}
	if orig, err := strconv.ParseInt(strings.TrimSpace(editor.setting.valueName()), 10, 64); err == nil {
		return orig, true
	}
	return 0, false
}

func editorAddInt64Clamped(value, delta int64) int64 {
	if delta > 0 && value > math.MaxInt64-delta {
		return math.MaxInt64
	}
	if delta < 0 && value < math.MinInt64-delta {
		return math.MinInt64
	}
	return value + delta
}

func (editor *settingEditor) stepNumeric(delta int64) {
	current, ok := editor.numericStepBase()
	var next int64
	if ok {
		next = editorAddInt64Clamped(current, delta)
	} else if editor.hasBounds {
		if delta >= 0 {
			next = editor.minValue
		} else {
			next = editor.maxValue
		}
	} else {
		next = delta
	}
	if editor.hasBounds {
		if next < editor.minValue {
			next = editor.minValue
		}
		if next > editor.maxValue {
			next = editor.maxValue
		}
	}
	formatted := strconv.FormatInt(next, 10)
	if len(formatted) <= editor.limit {
		editor.text = formatted
		editor.replaceText = false
		editor.validationErr = ""
	}
}

func (editor *settingEditor) validateNumeric() (string, string) {
	trimmed := strings.TrimSpace(editor.text)
	if trimmed == "" || trimmed == "-" {
		if editor.hasBounds {
			return "", fmt.Sprintf("Enter integer (%d..%d)", editor.minValue, editor.maxValue)
		}
		return "", "Enter a whole number"
	}
	parsed, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			if editor.hasBounds {
				return "", fmt.Sprintf("Out of range (%d..%d)", editor.minValue, editor.maxValue)
			}
			return "", "Number out of range"
		}
		if editor.hasBounds {
			return "", fmt.Sprintf("Enter integer (%d..%d)", editor.minValue, editor.maxValue)
		}
		return "", "Enter a whole number"
	}
	if editor.hasBounds && (parsed < editor.minValue || parsed > editor.maxValue) {
		return "", fmt.Sprintf("Out of range (%d..%d)", editor.minValue, editor.maxValue)
	}
	canonical := strconv.FormatInt(parsed, 10)
	if len(canonical) > editor.limit {
		return "", fmt.Sprintf("Maximum length is %d bytes", editor.limit)
	}
	return canonical, ""
}

func (editor *settingEditor) numericHintLine(avail int) string {
	if editor.hasBounds {
		wide := fmt.Sprintf("Range: %d..%d  (↑/↓ ±1, Shift+↑/↓ ±5)", editor.minValue, editor.maxValue)
		if displayWidth(wide) <= avail {
			return wide
		}
		compact := fmt.Sprintf("Range: %d..%d  ↑↓±1 S±5", editor.minValue, editor.maxValue)
		if displayWidth(compact) <= avail {
			return compact
		}
		return fmt.Sprintf("Range: %d..%d", editor.minValue, editor.maxValue)
	}
	wide := "Range: integer  (↑/↓ ±1, Shift+↑/↓ ±5)"
	if displayWidth(wide) <= avail {
		return wide
	}
	compact := "Integer  ↑↓±1 Shift±5"
	if displayWidth(compact) <= avail {
		return compact
	}
	return "Range: integer"
}

func drawEditorStyledLine(row, col int, label, style string) {
	if row < 1 || row > height {
		return
	}
	left, right, _ := panelBounds()
	if col < left+1+selectionPadding {
		col = left + 1 + selectionPadding
	}
	label = trimToWidth(label, max(1, right-selectionPadding-col))
	screen.setText(row, col, label, style)
}

func handleSettingEditorKey(event keyEvent, results chan<- actionResult) {
	editor := activeSettingEditor
	if editor == nil {
		return
	}
	if event == keyEscape || !editor.textMode && navigationKey(event) == keyBack {
		closeSettingEditor()
		setStatus("Edit cancelled. No setting changed.", false)
		return
	}
	if width < 40 || height < 20 {
		return
	}
	if editor.textMode {
		if r, ok := editorRune(event); ok {
			value := editor.text
			if editor.replaceText {
				value = ""
			}
			if editor.numericMode {
				if !editor.acceptsNumericRune(value, r) {
					editor.validationErr = editor.numericRuneError(value, r)
					requestUIRedraw()
					return
				}
				value += string(r)
				if len(value) > editor.limit {
					editor.validationErr = fmt.Sprintf("Max %d characters", editor.limit)
					requestUIRedraw()
					return
				}
				editor.text, editor.replaceText, editor.validationErr = value, false, ""
				requestUIRedraw()
				return
			}
			value += string(r)
			if len(value) > editor.limit {
				setStatus(fmt.Sprintf("Maximum length is %d bytes", editor.limit), true)
				return
			}
			editor.text, editor.replaceText = value, false
			requestUIRedraw()
			return
		}
		switch event {
		case keyUp:
			if editor.numericMode {
				editor.stepNumeric(1)
			}
		case keyDown:
			if editor.numericMode {
				editor.stepNumeric(-1)
			}
		case keyFineUp, keyPageUp:
			if editor.numericMode {
				editor.stepNumeric(5)
			}
		case keyFineDown, keyPageDown:
			if editor.numericMode {
				editor.stepNumeric(-5)
			}
		case keyBackspace:
			if editor.replaceText {
				editor.text = ""
			} else if len(editor.text) > 0 {
				_, size := utf8.DecodeLastRuneInString(editor.text)
				editor.text = editor.text[:len(editor.text)-size]
			}
			editor.replaceText = false
			editor.validationErr = ""
		case keyClearText:
			editor.text, editor.replaceText, editor.validationErr = "", false, ""
		case keyEnter:
			saveSettingEditor(results)
		}
	} else {
		previous := editor.choice
		step := 1
		if editor.gainMode && event != keyFineUp && event != keyFineDown {
			step = 2
		}
		switch navigationKey(event) {
		case keyUp:
			editor.choice = max(0, editor.choice-step)
		case keyDown:
			editor.choice = min(len(editor.choices)-1, editor.choice+step)
		case keyEnter:
			saveSettingEditor(results)
		}
		if editor.choice != previous {
			editor.choiceMoved = true
		}
	}
	requestUIRedraw()
}

func closeSettingEditor() {
	if activeSettingEditor != nil {
		currentSelection = activeSettingEditor.parentSelection
		activeSettingEditor = nil
	}
	requestUIRedraw()
}

func saveSettingEditor(results chan<- actionResult) {
	if width < 40 || height < 20 {
		setStatus("Make the terminal larger before saving", true)
		return
	}
	editor := *activeSettingEditor
	if editor.gainMode && editor.gainOffStep && !editor.choiceMoved {
		closeSettingEditor()
		setStatus("No change made.", false)
		return
	}
	wanted := editor.text
	if editor.numericMode {
		canonical, errMsg := editor.validateNumeric()
		if errMsg != "" {
			activeSettingEditor.validationErr = errMsg
			requestUIRedraw()
			return
		}
		wanted = canonical
	} else if !editor.textMode {
		wanted = editor.choices[editor.choice]
	}
	closeSettingEditor()
	if wanted == editor.setting.valueName() {
		setStatus("No change made.", false)
		startSettingsLoad(results, editor.scope)
		return
	}
	setStatus("Saving "+editor.setting.label()+"...", false)
	message := editor.setting.label() + " saved and read back from device"

	runUIAction(results, message, func() error {
		return editor.save(wanted)
	}, withSettingsRefresh(editor.scope))
}

func renderSettingEditor() {
	editor := activeSettingEditor
	if editor == nil {
		return
	}
	drawingBox()
	if width < 40 || height < 20 {
		drawCentered(6, trimToWidth("Needs 40x20 to edit", max(1, width-8)), false)
		drawSplitActionBar([]string{hintCancel}, nil)
		return
	}
	left, right, bottom := panelBounds()
	if editor.textMode {
		drawCenteredStyled(6, editor.setting.label(), styleTitle)
	} else {
		drawListHeading(editor.setting.label(), editor.choice, len(editor.choices))
	}
	drawListItem(8, left+4, "Device: "+editor.device.deviceName, false)
	if notice := editor.setting.restartNotice(); notice != "" {
		// Keep the warning itself visible when the full explanation cannot fit.
		if displayWidth(notice) > right-left-8 {
			notice = "May restart (model)."
			if editor.setting.needsConfigMode() {
				notice = "May restart; no calls."
			}
		}
		row := 9
		if editor.gainMode {
			row = 11
		}
		drawListItem(row, left+4, notice, false)
	}
	if editor.textMode {
		avail := max(1, right-selectionPadding-(left+4))
		if editor.numericMode {
			drawListItem(10, left+4, editor.numericHintLine(avail), false)
		} else {
			drawListItem(10, left+4, "Type a new value. Backspace edits; Ctrl+U clears.", false)
		}
		value := editor.text
		if value == "" {
			value = " "
		}
		drawListItem(11, left+4, value, true)
		help := strings.TrimSpace(editor.setting.detailLine())
		if editor.numericMode {
			if editor.validationErr != "" {
				drawEditorStyledLine(12, left+4, editor.validationErr, styleBattLow)
			} else if bottom-1 > 12 {
				hint := "Type digits. Backspace edits; Ctrl+U clears."
				if displayWidth(hint) > avail {
					hint = "Type digits; Ctrl+U clr"
				}
				drawListItem(12, left+4, hint, false)
			}
		} else {
			bytesRow := bottom - 1
			if help != "" {
				bytesRow = 12
			}
			drawListItem(bytesRow, left+4, fmt.Sprintf("%d/%d bytes", len(editor.text), editor.limit), false)
		}
		if help != "" && bottom-1 >= 13 {
			drawListItem(bottom-1, left+4, trimToWidth(help, max(1, right-left-6)), false)
		}
		drawSplitActionBar([]string{hintCancel}, []string{hintSave})
		return
	}
	top := 10
	if editor.gainMode {
		drawListItem(9, left+4, trimToWidth("Current: "+editor.setting.valueName(), max(1, right-left-8)), false)
		drawListItem(10, left+4, "↑↓ 1dB  Shift .5dB", false)
		top = 12
	}
	if editor.setting.restartNotice() != "" {
		top++
	}
	end := bottom
	// Reserve help only when there is still a separate row for a choice.
	if bottom-top >= 2 {
		end--
	}
	visible := max(1, end-top)
	start, windowEnd := listWindow(editor.choice, len(editor.choices), visible)
	drawListWindowHint(top-1, start, windowEnd, len(editor.choices))
	for index := start; index < windowEnd; index++ {
		label := editor.choices[index]
		if label == editor.setting.valueName() {
			label += " (current)"
		}
		drawListItem(top+index-start, left+4, label, index == editor.choice)
	}
	help := editor.setting.detailLine()
	if help == "" {
		help = "Choose a value. Nothing changes until you press Enter."
	}
	if end < bottom {
		drawListItem(bottom-1, left+4, trimToWidth(strings.TrimSpace(help), max(1, right-left-6)), false)
	}
	if editor.gainMode {
		drawSplitActionBar([]string{"Esc Cancel"}, []string{hintSave})
	} else {
		drawSplitActionBar([]string{"Esc/Q Cancel"}, []string{hintMove, hintSave})
	}
}

func closestEqualizerChoice(choices []string, current string) int {
	zero := 0
	for index, choice := range choices {
		if value, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(choice, "dB")), 64); err == nil && value == 0 {
			zero = index
			break
		}
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(current, "dB")), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return zero
	}
	closest, distance := zero, math.Inf(1)
	for index, choice := range choices {
		gain, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(choice, "dB")), 64)
		if err != nil || math.IsNaN(gain) || math.IsInf(gain, 0) {
			continue
		}
		if delta := math.Abs(gain - value); delta < distance {
			closest, distance = index, delta
		}
	}
	return closest
}
