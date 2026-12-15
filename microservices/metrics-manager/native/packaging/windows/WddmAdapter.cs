using System;
using System.Runtime.InteropServices;

public sealed class WddmAdapter : IDisposable {
    const ulong IncludeComputeOnly = 1;
    const int SegmentSize = 3, AdapterAddress = 6, NodePerfData = 61, AdapterPerfData = 62;
    const int NodeStatistics = 5;

    [StructLayout(LayoutKind.Sequential)]
    struct Adapter {
        public uint Handle, Low, High, Sources, Preferred;
    }

    [StructLayout(LayoutKind.Sequential)]
    struct Enumeration {
        public ulong Filter;
        public uint Count;
        public IntPtr Adapters;
    }

    [StructLayout(LayoutKind.Sequential)]
    struct Query {
        public uint Handle;
        public int Type;
        public IntPtr Data;
        public int Size;
    }

    [StructLayout(LayoutKind.Explicit, Size = 0x328)]
    struct D3dkmtQueryStatisticsX64 {
        [FieldOffset(0)] public int Type;
        [FieldOffset(4)] public uint Low;
        [FieldOffset(8)] public uint High;
        [FieldOffset(24)] public long GlobalNodeRunningTime;
        [FieldOffset(0x320)] public uint NodeId;
    }

    [DllImport("gdi32.dll")]
    static extern int D3DKMTEnumAdapters3(ref Enumeration enumeration);
    [DllImport("gdi32.dll")]
    static extern int D3DKMTCloseAdapter(ref uint handle);
    [DllImport("gdi32.dll")]
    static extern int D3DKMTQueryAdapterInfo(ref Query query);
    [DllImport("gdi32.dll")]
    static extern int D3DKMTQueryStatistics(ref D3dkmtQueryStatisticsX64 stats);

    Adapter adapter;
    uint bus, device, function;
    public string Luid { get { return String.Format("luid_0x{0:x8}_0x{1:x8}", adapter.High, adapter.Low); } }

    public static WddmAdapter Open(uint bus, uint device, uint function) {
        if (IntPtr.Size != 8) throw new PlatformNotSupportedException("Requires Windows x64");
        var enumeration = new Enumeration { Filter = IncludeComputeOnly };
        if (D3DKMTEnumAdapters3(ref enumeration) != 0 || enumeration.Count == 0) return null;
        var adapters = new Adapter[enumeration.Count];
        var pinned = GCHandle.Alloc(adapters, GCHandleType.Pinned);
        try {
            enumeration.Adapters = pinned.AddrOfPinnedObject();
            if (D3DKMTEnumAdapters3(ref enumeration) != 0) return null;
            for (int index = 0; index < enumeration.Count; index++) {
                var candidate = new WddmAdapter { adapter = adapters[index], bus = bus, device = device, function = function };
                var address = candidate.Read(AdapterAddress, 12);
                if (address != null && BitConverter.ToUInt32(address, 0) == bus &&
                    BitConverter.ToUInt32(address, 4) == device && BitConverter.ToUInt32(address, 8) == function) {
                    adapters[index].Handle = 0;
                    return candidate;
                }
            }
            return null;
        } finally {
            foreach (var entry in adapters) {
                uint handle = entry.Handle;
                if (handle != 0) D3DKMTCloseAdapter(ref handle);
            }
            pinned.Free();
        }
    }

    byte[] Read(int type, int size) {
        var data = new byte[size];
        var pinned = GCHandle.Alloc(data, GCHandleType.Pinned);
        try {
            var query = new Query { Handle = adapter.Handle, Type = type, Data = pinned.AddrOfPinnedObject(), Size = size };
            return D3DKMTQueryAdapterInfo(ref query) == 0 ? data : null;
        } finally {
            pinned.Free();
        }
    }

    public long? NodeRunningTime(uint nodeId) {
        var stats = new D3dkmtQueryStatisticsX64 {
            Type = NodeStatistics, Low = adapter.Low, High = adapter.High, NodeId = nodeId
        };
        if (D3DKMTQueryStatistics(ref stats) != 0) return null;
        return stats.GlobalNodeRunningTime;
    }

    public ulong? SharedMemoryBytes() {
        var data = Read(SegmentSize, 24);
        if (data == null) return null;
        return BitConverter.ToUInt64(data, 16);
    }

    public uint? TemperatureDeciC() {
        var data = Read(AdapterPerfData, 64);
        if (data == null) return null;
        return BitConverter.ToUInt32(data, 56);
    }

    public ulong[] NodeZeroClocksHz() {
        var data = Read(NodePerfData, 56);
        if (data == null) return null;
        return new[] { BitConverter.ToUInt64(data, 8), BitConverter.ToUInt64(data, 16) };
    }

    [StructLayout(LayoutKind.Explicit, Size = 56)]
    struct PciProperties {
        [FieldOffset(0)] public uint StructureType;
        [FieldOffset(16)] public uint Domain;
        [FieldOffset(20)] public uint Bus;
        [FieldOffset(24)] public uint Device;
        [FieldOffset(28)] public uint Function;
    }

    [StructLayout(LayoutKind.Explicit, Size = 48)]
    struct FrequencyProperties {
        [FieldOffset(0)] public uint StructureType;
        [FieldOffset(16)] public uint Type;
        [FieldOffset(32)] public double MinMHz;
        [FieldOffset(40)] public double MaxMHz;
    }

    [StructLayout(LayoutKind.Explicit, Size = 64)]
    public struct FrequencyState {
        [FieldOffset(0)] internal uint StructureType;
        [FieldOffset(24)] public double RequestedMHz;
        [FieldOffset(48)] public double ActualMHz;
    }

    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")] static extern int zesInit(uint flags);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")] static extern int zesDriverGet(ref uint count, [Out] IntPtr[] drivers);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")] static extern int zesDeviceGet(IntPtr driver, ref uint count, [Out] IntPtr[] devices);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")] static extern int zesDevicePciGetProperties(IntPtr gpu, ref PciProperties pci);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")] static extern int zesDeviceEnumFrequencyDomains(IntPtr gpu, ref uint count, [Out] IntPtr[] domains);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")] static extern int zesFrequencyGetProperties(IntPtr domain, ref FrequencyProperties properties);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")] static extern int zesFrequencyGetState(IntPtr domain, ref FrequencyState state);

    IntPtr gpuDomain;
    public double MinMHz { get; private set; }
    public double MaxMHz { get; private set; }

    public void OpenGpuClock() {
        if (zesInit(0) != 0) return;
        uint driverCount = 0;
        if (zesDriverGet(ref driverCount, null) != 0 || driverCount == 0) return;
        var drivers = new IntPtr[driverCount];
        if (zesDriverGet(ref driverCount, drivers) != 0) return;
        foreach (var driver in drivers) {
            uint deviceCount = 0;
            if (zesDeviceGet(driver, ref deviceCount, null) != 0 || deviceCount == 0) continue;
            var devices = new IntPtr[deviceCount];
            if (zesDeviceGet(driver, ref deviceCount, devices) != 0) continue;
            foreach (var gpu in devices) {
                var pci = new PciProperties { StructureType = 2 };
                if (zesDevicePciGetProperties(gpu, ref pci) != 0 || pci.Domain != 0 || pci.Bus != bus ||
                    pci.Device != device || pci.Function != function) continue;
                uint count = 0;
                if (zesDeviceEnumFrequencyDomains(gpu, ref count, null) != 0 || count == 0) continue;
                var domains = new IntPtr[count];
                if (zesDeviceEnumFrequencyDomains(gpu, ref count, domains) != 0) continue;
                foreach (var domain in domains) {
                    var properties = new FrequencyProperties { StructureType = 9 };
                    if (zesFrequencyGetProperties(domain, ref properties) != 0 || properties.Type != 0) continue;
                    gpuDomain = domain;
                    MinMHz = properties.MinMHz;
                    MaxMHz = properties.MaxMHz;
                    return;
                }
            }
        }
    }

    public FrequencyState? GpuClock() {
        if (gpuDomain == IntPtr.Zero) return null;
        var state = new FrequencyState { StructureType = 0x1b };
        if (zesFrequencyGetState(gpuDomain, ref state) != 0) return null;
        return state;
    }

    [StructLayout(LayoutKind.Explicit, Size = 368)]
    public struct LevelZeroProperties {
        [FieldOffset(0)] internal uint StructureType;
        [FieldOffset(16)] internal uint Type;
        [FieldOffset(20)] internal uint Vendor;
        [FieldOffset(24)] internal uint Device;
        [FieldOffset(36)] public uint CoreClockRate;
        [FieldOffset(72)] public uint MaxTiles;
    }

    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")]
    static extern int zeInit(uint flags);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")]
    static extern int zeDriverGet(ref uint count, out IntPtr driver);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")]
    static extern int zeDeviceGet(IntPtr driver, ref uint count, out IntPtr device);
    [DefaultDllImportSearchPaths(DllImportSearchPath.System32)]
    [DllImport("ze_loader.dll")]
    static extern int zeDeviceGetProperties(IntPtr device, ref LevelZeroProperties properties);

    public static LevelZeroProperties? ReadLimits() {
        const uint VpuOnly = 2;
        uint count = 1;
        IntPtr driver, device;
        var properties = new LevelZeroProperties { StructureType = 3 };
        if (zeInit(VpuOnly) != 0 || zeDriverGet(ref count, out driver) != 0 || count != 1 ||
            zeDeviceGet(driver, ref count, out device) != 0 || count != 1 ||
            zeDeviceGetProperties(device, ref properties) != 0 || properties.Type != 5 ||
            properties.Vendor != 0x8086 || properties.Device != 0xb03e) return null;
        return properties;
    }

    public void Dispose() {
        if (adapter.Handle != 0) D3DKMTCloseAdapter(ref adapter.Handle);
        adapter.Handle = 0;
    }
}