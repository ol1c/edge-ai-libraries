using Microsoft.Win32.SafeHandles;
using System;
using System.ComponentModel;
using System.Runtime.InteropServices;

public sealed class PtlTelemetry : IDisposable {
    static readonly Guid TelemetryInterface = new Guid("3dfb2563-5c44-4c59-8d80-baea7d06e6b8");
    const uint PtlNormal = 0x03086000, PtlDwords = 838;
    const uint DiscoverySize = 0x99984000, Discovery = 0x99984004, ReadQword = 0x9998400c;
    readonly SafeFileHandle handle;
    readonly uint region;

    [DllImport("cfgmgr32.dll", CharSet = CharSet.Unicode)]
    static extern int CM_Get_Device_Interface_List_Size(out uint size, ref Guid id, string device, uint flags);
    [DllImport("cfgmgr32.dll", CharSet = CharSet.Unicode)]
    static extern int CM_Get_Device_Interface_List(ref Guid id, string device, [Out] char[] buffer, uint size, uint flags);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    static extern SafeFileHandle CreateFile(string path, uint access, uint share, IntPtr security,
        uint creation, uint attributes, IntPtr template);
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern bool DeviceIoControl(SafeFileHandle file, uint code, uint[] request, int requestSize,
        [Out] byte[] output, int size, out int returned, IntPtr overlapped);

    PtlTelemetry(SafeFileHandle file, uint index) {
        handle = file;
        region = index;
    }

    static byte[] Read(SafeFileHandle file, uint code, uint[] request, int size) {
        var output = new byte[size];
        int returned;
        if (!DeviceIoControl(file, code, request, request == null ? 0 : request.Length * 4,
                             output, size, out returned, IntPtr.Zero))
            throw new Win32Exception(Marshal.GetLastWin32Error());
        if (returned != size) throw new InvalidOperationException("Incomplete Intel PMT response");
        return output;
    }

    public static PtlTelemetry Open() {
        Guid id = TelemetryInterface;
        uint length;
        if (CM_Get_Device_Interface_List_Size(out length, ref id, null, 0) != 0 || length <= 1) return null;
        var names = new char[length];
        if (CM_Get_Device_Interface_List(ref id, null, names, length, 0) != 0) return null;
        var paths = new string(names).Split(new[] { '\0' }, StringSplitOptions.RemoveEmptyEntries);
        if (paths.Length != 1) return null;
        var file = CreateFile(paths[0], 0x80000000, 3, IntPtr.Zero, 3, 0, IntPtr.Zero);
        if (file.IsInvalid) throw new Win32Exception(Marshal.GetLastWin32Error());
        try {
            int size = BitConverter.ToInt32(Read(file, DiscoverySize, null, 4), 0);
            if (size < 24 || size > 16384) return null;
            var data = Read(file, Discovery, null, size);
            uint count = BitConverter.ToUInt32(data, 4);
            if (BitConverter.ToUInt32(data, 0) != 0 || count > (size - 8) / 16) return null;
            for (int index = 0; index < count; index++) {
                int offset = 8 + 16 * index;
                if (BitConverter.ToUInt32(data, offset) != 0 || BitConverter.ToUInt32(data, offset + 8) != PtlNormal ||
                    BitConverter.ToUInt32(data, offset + 12) != PtlDwords) continue;
                var sensor = new PtlTelemetry(file, BitConverter.ToUInt32(data, offset + 4));
                file = null;
                return sensor;
            }
            return null;
        } finally {
            if (file != null) file.Dispose();
        }
    }

    byte[] Container(uint index) {
        return Read(handle, ReadQword, new uint[] { 0, region, index, 1 }, 8);
    }

    public int NpuTemperatureC() { return (sbyte)Container(15)[4]; }
    public byte NpuTileConfigRaw() { return Container(3)[2]; }
    public int GpuTemperatureC() { return (sbyte)Container(15)[7]; }
    public int[] CoreMaximaC() {
        var cores = Container(16);
        var modules = Container(17);
        return new int[] { (sbyte)cores[1], (sbyte)cores[3], (sbyte)cores[5], (sbyte)cores[7],
                           (sbyte)modules[1], (sbyte)modules[3], (sbyte)modules[5] };
    }
    public ulong PackageEnergyTicks() { return BitConverter.ToUInt64(Container(203), 0); }
    public ulong NpuEnergyTicks() { return BitConverter.ToUInt64(Container(206), 0); }
    public uint NpuTransferTicks() { return BitConverter.ToUInt32(Container(387), 0); }
    public void Dispose() { handle.Dispose(); }
}