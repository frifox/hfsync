// Draws the app icon: swift icon.swift out.iconset && iconutil -c icns out.iconset
import AppKit
let dir = CommandLine.arguments[1]
try! FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
func color(_ hex: Int) -> NSColor {
    NSColor(srgbRed: CGFloat(hex >> 16 & 255) / 255, green: CGFloat(hex >> 8 & 255) / 255, blue: CGFloat(hex & 255) / 255, alpha: 1)
}
func draw(_ px: Int) -> Data {
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: px, pixelsHigh: px, bitsPerSample: 8, samplesPerPixel: 4,
                               hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    NSGraphicsContext.current!.cgContext.scaleBy(x: CGFloat(px) / 1024, y: CGFloat(px) / 1024)
    let tile = NSBezierPath(roundedRect: NSRect(x: 100, y: 100, width: 824, height: 824), xRadius: 186, yRadius: 186)
    NSGradient(starting: color(0x3A3F48), ending: color(0x1C1F24))!.draw(in: tile, angle: -90)
    for (y, fill) in [(540, 0x5E97F2), (260, 0xEDA34F)] { // this Mac, backup
        color(fill).setFill()
        NSBezierPath(roundedRect: NSRect(x: 232, y: y, width: 560, height: 224), xRadius: 56, yRadius: 56).fill()
        color(0x1C1F24).setFill()
        NSBezierPath(ovalIn: NSRect(x: 676, y: y + 84, width: 56, height: 56)).fill()
        NSBezierPath(roundedRect: NSRect(x: 292, y: y + 96, width: 250, height: 32), xRadius: 16, yRadius: 16).fill()
    }
    return rep.representation(using: .png, properties: [:])!
}
for s in [16, 32, 128, 256, 512] {
    for k in [1, 2] {
        try! draw(s * k).write(to: URL(fileURLWithPath: "\(dir)/icon_\(s)x\(s)\(k == 2 ? "@2x" : "").png"))
    }
}
