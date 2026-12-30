package main

import (
	"fmt"
	"strings"
)

type columnRule struct {
	category, minimum, maximum, keyTable, set string
}

func validationTable(schema []table) (table, error) {
	validation := table{
		name:    "_Validation",
		columns: "Table Column Nullable MinValue MaxValue KeyTable KeyColumn Category Set Description",
		types:   "s32 s32 s4 I4 I4 S255 I2 S32 S255 S255",
		keys:    "Table Column",
	}
	id := columnRule{category: "Identifier"}
	text := columnRule{category: "Text"}
	formatted := columnRule{category: "Formatted"}
	condition := columnRule{category: "Condition"}
	component := columnRule{category: "Identifier", keyTable: "Component"}
	directory := columnRule{category: "Identifier", keyTable: "Directory"}
	feature := columnRule{category: "Identifier", keyTable: "Feature"}
	short := columnRule{minimum: "0", maximum: "32767"}
	long := columnRule{minimum: "0", maximum: "2147483647"}
	bound := columnRule{minimum: "-2147483647", maximum: "2147483647"}
	sequence := map[string]columnRule{
		"Action": id, "Condition": condition, "Sequence": {minimum: "-4", maximum: "32767"},
	}
	rules := map[string]map[string]columnRule{
		"Property":  {"Property": id, "Value": text},
		"Directory": {"Directory": id, "Directory_Parent": directory, "DefaultDir": {category: "DefaultDir"}},
		"Component": {
			"Component": id, "ComponentId": {category: "Guid"}, "Directory_": directory,
			"Attributes": short, "Condition": condition,
			"KeyPath": {category: "Identifier", keyTable: "File;Registry;ODBCDataSource"},
		},
		"Registry": {
			"Registry": id, "Root": {minimum: "-1", maximum: "3"}, "Key": {category: "RegPath"},
			"Name": formatted, "Value": formatted, "Component_": component,
		},
		"Environment": {"Environment": id, "Name": text, "Value": formatted, "Component_": component},
		"Feature": {
			"Feature": id, "Feature_Parent": feature, "Title": text, "Description": text,
			"Display": short, "Level": short, "Directory_": {category: "UpperCase", keyTable: "Directory"},
			"Attributes": {set: "0;1;2;4;5;6;8;9;10;16;17;18;20;21;22;24;25;26;32;33;34;36;37;38;48;49;50;52;53;54"},
		},
		"FeatureComponents": {"Feature_": feature, "Component_": component},
		"File": {
			"File": id, "Component_": component, "FileName": {category: "Filename"}, "FileSize": long,
			"Version": {category: "Version", keyTable: "File"}, "Language": {category: "Language"},
			"Attributes": short, "Sequence": {minimum: "1", maximum: "32767"},
		},
		"Media": {
			"DiskId": {minimum: "1", maximum: "32767"}, "LastSequence": long, "DiskPrompt": text,
			"Cabinet": {category: "Cabinet"}, "VolumeLabel": text, "Source": {category: "Property"},
		},
		"RemoveFile": {
			"FileKey": id, "Component_": component, "FileName": {category: "WildCardFilename"},
			"DirProperty": id, "InstallMode": {set: "1;2;3"},
		},
		"Upgrade": {
			"UpgradeCode": {category: "Guid"}, "VersionMin": text, "VersionMax": text,
			"Language": {category: "Language"}, "Attributes": long, "Remove": formatted,
			"ActionProperty": {category: "UpperCase"},
		},
		"LaunchCondition": {"Condition": condition, "Description": formatted},
		"Binary":          {"Name": id, "Data": {category: "Binary"}},
		"CustomAction": {
			"Action": id, "Type": {minimum: "1", maximum: "32767"}, "Source": {category: "CustomSource"},
			"Target": formatted, "ExtendedType": long,
		},
		"AdminExecuteSequence":   sequence,
		"InstallExecuteSequence": sequence,
		"_Validation": {
			"Table": id, "Column": id, "Nullable": {set: "Y;N"}, "MinValue": bound, "MaxValue": bound,
			"KeyTable": id, "KeyColumn": {minimum: "1", maximum: "32"}, "Set": text, "Description": text,
			"Category": {set: "Text;Formatted;Template;Condition;Guid;Path;Version;Language;Identifier;Binary;UpperCase;LowerCase;Filename;Paths;AnyPath;WildCardFilename;RegPath;CustomSource;Property;Cabinet;Shortcut;FormattedSDDLText;Integer;DoubleInteger;TimeDate;DefaultDir"},
		},
	}
	for _, data := range append(schema, validation) {
		columns, types := strings.Fields(data.columns), strings.Fields(data.types)
		if len(columns) != len(types) {
			return table{}, fmt.Errorf("%s: inconsistent column and type counts", data.name)
		}
		for index, column := range columns {
			rule, ok := rules[data.name][column]
			if !ok {
				return table{}, fmt.Errorf("missing MSI validation rule for %s.%s", data.name, column)
			}
			nullable := "N"
			if strings.ToUpper(types[index]) == types[index] {
				nullable = "Y"
			}
			keyColumn := ""
			if rule.keyTable != "" {
				keyColumn = "1"
			}
			validation.rows = append(validation.rows, []string{
				data.name, column, nullable, rule.minimum, rule.maximum, rule.keyTable, keyColumn, rule.category, rule.set, "",
			})
		}
	}
	return validation, nil
}
