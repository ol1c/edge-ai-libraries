package main

import "strconv"

const (
	productName  = "Metrics Manager"
	manufacturer = "Intel Corporation"
	upgradeCode  = "{63BF7E14-5C50-49F4-B07B-FD0E3CBC914B}"
)

var payload = []struct{ id, component, filename string }{
	{"License", "Registration", "LICENSE.txt"},
	{"Notices", "Registration", "THIRDP~1.TXT|third-party.txt"},
	{"Client", "Dashboard", "mm-tui.exe"},
	{"Plugin", "Collector", "MMPLUG~1.EXE|mm-plugin-windows.exe"},
	{"Uninstaller", "Collector", "UNINST~1.PS1|uninstall-windows.ps1"},
	{"Telegraf", "Collector", "telegraf.exe"},
	{"TelegrafConfig", "Collector", "TELEGR~1.CON|telegraf-windows.conf"},
	{"Options", "Defaults", "METRIC~1.CON|metrics-options.conf"},
	{"DashboardConfig", "Defaults", "TUIDAS~1.JSO|tui-dashboard.json"},
	{"ChartsConfig", "Defaults", "TUICHA~1.JSO|tui-charts.json"},
}

func tables(version, productCode string, files [][]string) []table {
	const key = `Software\MetricsManager`
	const maintain = `(MM_UPGRADE OR Installed) AND NOT (REMOVE~="ALL" OR UPGRADINGPRODUCTCODE)`
	return []table{
		{"Property", "Property Value", "s72 l0", "Property", [][]string{
			{"ProductName", productName}, {"Manufacturer", manufacturer}, {"ProductLanguage", "1033"},
			{"ProductCode", productCode}, {"UpgradeCode", upgradeCode}, {"ProductVersion", version},
			{"SecureCustomProperties", "MM_UPGRADE;MM_DOWNGRADE"},
		}},
		{"Directory", "Directory Directory_Parent DefaultDir", "s72 S72 l255", "Directory", [][]string{
			{"TARGETDIR", "", "SourceDir"}, {"LocalAppDataFolder", "TARGETDIR", "."},
			{"AppDir", "LocalAppDataFolder", "METRIC~1|MetricsManager"}, {"BinDir", "AppDir", "bin"},
			{"RuntimeDir", "AppDir", "runtime"}, {"DefaultsDir", "AppDir", "defaults"},
		}},
		{"Component", "Component ComponentId Directory_ Attributes Condition KeyPath", "s72 S38 s72 i2 S255 S72", "Component", [][]string{
			{"Registration", "{3F2C4925-B82F-4EAD-84AF-E3C932D9C6A5}", "AppDir", "260", "", "ProductKey"},
			{"Dashboard", "{70CE9491-CA3D-4F87-98E7-1440E4957209}", "BinDir", "260", "", "BinKey"},
			{"Collector", "{A73DE66C-38A7-4B02-8289-244467BF16C3}", "RuntimeDir", "260", "", "RuntimeKey"},
			{"Defaults", "{491134D4-1195-489E-8833-7C6AF0E9BDAF}", "DefaultsDir", "260", "", "DefaultsKey"},
		}},
		{"Registry", "Registry Root Key Name Value Component_", "s72 i2 l255 L255 L0 s72", "Registry", [][]string{
			{"ProductKey", "1", key, "ProductCode", "[ProductCode]", "Registration"},
			{"BinKey", "1", key, "Bin", "[BinDir]", "Dashboard"},
			{"RuntimeKey", "1", key, "Runtime", "[RuntimeDir]", "Collector"},
			{"DefaultsKey", "1", key, "Defaults", "[DefaultsDir]", "Defaults"},
		}},
		{"Environment", "Environment Name Value Component_", "s72 l255 L255 s72", "Environment", [][]string{
			{"UserPath", "=-PATH", "[~];[AppDir]bin", "Dashboard"},
		}},
		{"Feature", "Feature Feature_Parent Title Description Display Level Directory_ Attributes", "s38 S38 L64 L255 I2 i2 S72 i2", "Feature", [][]string{
			{"MetricsManager", "", productName, "", "2", "1", "", "0"},
		}},
		{"FeatureComponents", "Feature_ Component_", "s38 s72", "Feature_ Component_", [][]string{
			{"MetricsManager", "Registration"}, {"MetricsManager", "Dashboard"}, {"MetricsManager", "Collector"}, {"MetricsManager", "Defaults"},
		}},
		{"File", "File Component_ FileName FileSize Version Language Attributes Sequence", "s72 s72 l255 i4 S72 S20 I2 i2", "File", files},
		{"Media", "DiskId LastSequence DiskPrompt Cabinet VolumeLabel Source", "i2 i2 L64 S255 S32 S72", "DiskId", [][]string{
			{"1", strconv.Itoa(len(files)), "", "#payload.cab", "", ""},
		}},
		{"RemoveFile", "FileKey Component_ FileName DirProperty InstallMode", "s72 s72 L255 s72 i2", "FileKey", [][]string{
			{"RemoveApp", "Registration", "", "AppDir", "2"}, {"RemoveBin", "Dashboard", "", "BinDir", "2"},
			{"RemoveRuntime", "Collector", "", "RuntimeDir", "2"}, {"RemoveDefaults", "Defaults", "", "DefaultsDir", "2"},
		}},
		{"Upgrade", "UpgradeCode VersionMin VersionMax Language Attributes Remove ActionProperty", "s38 S20 S20 S255 i4 S255 s72", "UpgradeCode VersionMin VersionMax Language Attributes", [][]string{
			{upgradeCode, "", version, "", "1", "", "MM_UPGRADE"},
			{upgradeCode, version, "", "", "258", "", "MM_DOWNGRADE"},
		}},
		{"LaunchCondition", "Condition Description", "s255 l255", "Condition", [][]string{
			{"NOT ALLUSERS", "Install Metrics Manager for the current user only."},
			{"NOT MM_DOWNGRADE", "The same or a newer version of Metrics Manager is installed."},
		}},
		{"Binary", "Name Data", "s72 v0", "Name", nil},
		{"CustomAction", "Action Type Source Target ExtendedType", "s72 i2 S72 S255 I4", "Action", [][]string{
			{"PrepareUpdate", "2", "MaintenanceClient", "-msi-action=prepare", ""},
			{"StopForRemoval", "34", "AppDir", `"[BinDir]mm-tui.exe" -msi-action=remove`, ""},
			{"StartAfterInstall", "82", "Client", "-msi-action=install", ""},
			{"ResumeAfterUpdate", "82", "Client", "-msi-action=resume", ""},
			{"ResumeOnRollback", "1362", "Client", "-msi-action=resume", ""},
		}},
		{"AdminExecuteSequence", "Action Condition Sequence", "s72 S255 I2", "Action", [][]string{
			{"CostInitialize", "", "800"}, {"FileCost", "", "900"}, {"CostFinalize", "", "1000"},
			{"InstallValidate", "", "1400"}, {"InstallInitialize", "", "1500"}, {"InstallAdminPackage", "", "3900"},
			{"InstallFiles", "", "4000"}, {"InstallFinalize", "", "6600"},
		}},
		{"InstallExecuteSequence", "Action Condition Sequence", "s72 S255 I2", "Action", [][]string{
			{"FindRelatedProducts", "", "25"}, {"LaunchConditions", "", "100"}, {"ValidateProductID", "", "700"},
			{"CostInitialize", "", "800"}, {"FileCost", "", "900"}, {"CostFinalize", "", "1000"}, {"MigrateFeatureStates", "", "1200"},
			{"StopForRemoval", `Installed AND REMOVE~="ALL" AND NOT UPGRADINGPRODUCTCODE`, "1398"}, {"PrepareUpdate", maintain, "1399"},
			{"InstallValidate", "", "1400"}, {"InstallInitialize", "", "1500"}, {"ResumeOnRollback", maintain, "1501"},
			{"ProcessComponents", "", "1600"}, {"UnpublishFeatures", "", "1800"}, {"RemoveRegistryValues", "", "2600"},
			{"RemoveEnvironmentStrings", "", "3300"}, {"RemoveFiles", "", "3500"}, {"InstallFiles", "", "4000"},
			{"WriteRegistryValues", "", "5000"}, {"WriteEnvironmentStrings", "", "5200"},
			{"RegisterUser", "", "6000"}, {"RegisterProduct", "", "6100"}, {"PublishFeatures", "", "6300"}, {"PublishProduct", "", "6400"},
			{"InstallExecute", "NOT Installed OR REINSTALL", "6500"}, {"RemoveExistingProducts", "", "6550"}, {"InstallFinalize", "", "6600"},
			{"StartAfterInstall", "NOT Installed AND NOT MM_UPGRADE AND NOT REMOVE", "6601"}, {"ResumeAfterUpdate", maintain, "6602"},
		}},
	}
}
