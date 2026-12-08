package propdefs

import (
	"encoding/json"
	"fmt"
)

// Operation is one step of a property's read or write list. Kind is the
// typeName from the file; exactly one of the pointers is set for the kinds
// this package runs. Unknown kinds keep their Kind so Eligible and
// WriteEligible can name them.
type Operation struct {
	Kind          string
	GNPRead       *GNPRead
	GNPWrite      *GNPWrite
	Assign        *Assign
	Concat        *Concat
	Compare       *Compare
	AssignIf      *AssignIf
	BitmaskInsert *BitmaskInsert
}

// GNPRead sends one query and decodes the reply into a variable.
type GNPRead struct {
	Command        int
	Subcommand     int
	Address        *int
	VariableName   string
	Convert        *ByteConverter
	RequestConvert *RequestConvert
}

// GNPWrite encodes a variable and sends one GNP command.
type GNPWrite struct {
	Command      int
	Subcommand   int
	Address      *int
	VariableName string
	Convert      *ByteConverter
}

// RequestConvert encodes a variable into the query payload.
type RequestConvert struct {
	InputName string        `json:"inputName"`
	Convert   ByteConverter `json:"convert"`
}

// Assign copies a variable through a converter chain.
type Assign struct {
	From    string
	To      string
	Convert []JSONConverter
}

// Concat appends two lists.
type Concat struct {
	First, Second, Output string
}

// Compare is equals or notEquals.
type Compare struct {
	Operand1, Operand2, Output string
}

// AssignIf copies Then or Else depending on a boolean variable.
type AssignIf struct {
	Condition, Then, Else, Output string
}

// BitmaskInsert replaces a bit field of Target with Value and stores the
// result in Into.
type BitmaskInsert struct {
	Value, Into, Target string
	Offset, BitCount    int
}

type rawOperation struct {
	TypeName       string          `json:"typeName"`
	Command        int             `json:"command"`
	Subcommand     int             `json:"subcommand"`
	Address        *int            `json:"address"`
	VariableName   string          `json:"variableName"`
	Convert        json.RawMessage `json:"convert"`
	RequestConvert *RequestConvert `json:"requestConvert"`
	From           string          `json:"from"`
	To             string          `json:"to"`
	First          string          `json:"first"`
	Second         string          `json:"second"`
	Output         string          `json:"output"`
	Operand1       string          `json:"operand1"`
	Operand2       string          `json:"operand2"`
	Condition      string          `json:"condition"`
	Then           string          `json:"then"`
	Else           string          `json:"else"`
	Value          string          `json:"value"`
	Into           string          `json:"into"`
	Target         string          `json:"target"`
	Offset         int             `json:"offset"`
	BitCount       int             `json:"bitCount"`
}

// UnmarshalJSON decodes an operation by its typeName.
func (op *Operation) UnmarshalJSON(data []byte) error {
	var raw rawOperation
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*op = Operation{Kind: raw.TypeName}
	switch raw.TypeName {
	case "gnpRead":
		read := &GNPRead{Command: raw.Command, Subcommand: raw.Subcommand, Address: raw.Address, VariableName: raw.VariableName, RequestConvert: raw.RequestConvert}
		if len(raw.Convert) > 0 {
			var convert ByteConverter
			if err := json.Unmarshal(raw.Convert, &convert); err != nil {
				return fmt.Errorf("gnpRead convert: %w", err)
			}
			read.Convert = &convert
		}
		op.GNPRead = read
	case "gnpWrite":
		write := &GNPWrite{Command: raw.Command, Subcommand: raw.Subcommand, Address: raw.Address, VariableName: raw.VariableName}
		if len(raw.Convert) > 0 {
			var convert ByteConverter
			if err := json.Unmarshal(raw.Convert, &convert); err != nil {
				return fmt.Errorf("gnpWrite convert: %w", err)
			}
			write.Convert = &convert
		}
		op.GNPWrite = write
	case "assign":
		assign := &Assign{From: raw.From, To: raw.To}
		if len(raw.Convert) > 0 {
			if err := json.Unmarshal(raw.Convert, &assign.Convert); err != nil {
				return fmt.Errorf("assign convert: %w", err)
			}
		}
		op.Assign = assign
	case "concat":
		op.Concat = &Concat{First: raw.First, Second: raw.Second, Output: raw.Output}
	case "equals", "notEquals":
		op.Compare = &Compare{Operand1: raw.Operand1, Operand2: raw.Operand2, Output: raw.Output}
	case "assignIf":
		op.AssignIf = &AssignIf{Condition: raw.Condition, Then: raw.Then, Else: raw.Else, Output: raw.Output}
	case "bitmaskInsert":
		op.BitmaskInsert = &BitmaskInsert{Value: raw.Value, Into: raw.Into, Target: raw.Target, Offset: raw.Offset, BitCount: raw.BitCount}
	}
	return nil
}
