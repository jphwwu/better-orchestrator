#!/usr/bin/env swift
// Draws the icon of Better Orchestrator.app into internal/local/notifier/AppIcon.icns.
// The icon is committed; run this only to change it:
//
//   swift scripts/make-notifier-icon.swift

import AppKit
import Foundation

let size = 1024
let outputDirectory = URL(fileURLWithPath: CommandLine.arguments.count > 1
    ? CommandLine.arguments[1] : "internal/local/notifier")

func drawIcon(pixels: Int) -> Data {
    let bitmap = NSBitmapImageRep(
        bitmapDataPlanes: nil, pixelsWide: pixels, pixelsHigh: pixels, bitsPerSample: 8,
        samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB,
        bytesPerRow: 0, bitsPerPixel: 0)!
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: bitmap)

    let scale = CGFloat(pixels) / CGFloat(size)
    let inset = 100 * scale
    let tile = NSRect(x: inset, y: inset, width: CGFloat(pixels) - 2 * inset, height: CGFloat(pixels) - 2 * inset)
    let shape = NSBezierPath(roundedRect: tile, xRadius: 185 * scale, yRadius: 185 * scale)
    NSGradient(colors: [NSColor(red: 0.20, green: 0.24, blue: 0.62, alpha: 1), NSColor(red: 0.43, green: 0.27, blue: 0.80, alpha: 1)])!
        .draw(in: shape, angle: -60)

    let style = NSMutableParagraphStyle()
    style.alignment = .center
    let attributes: [NSAttributedString.Key: Any] = [
        .font: NSFont.systemFont(ofSize: 400 * scale, weight: .heavy),
        .foregroundColor: NSColor.white,
        .paragraphStyle: style,
    ]
    let text = NSAttributedString(string: "BO", attributes: attributes)
    let height = text.size().height
    text.draw(in: NSRect(x: tile.minX, y: tile.midY - height / 2, width: tile.width, height: height))

    NSGraphicsContext.restoreGraphicsState()
    return bitmap.representation(using: .png, properties: [:])!
}

let iconset = FileManager.default.temporaryDirectory.appendingPathComponent("AppIcon-\(UUID().uuidString).iconset")
try FileManager.default.createDirectory(at: iconset, withIntermediateDirectories: true)
for base in [16, 32, 128, 256] {
    try drawIcon(pixels: base).write(to: iconset.appendingPathComponent("icon_\(base)x\(base).png"))
    try drawIcon(pixels: base * 2).write(to: iconset.appendingPathComponent("icon_\(base)x\(base)@2x.png"))
}

let process = Process()
process.executableURL = URL(fileURLWithPath: "/usr/bin/iconutil")
process.arguments = ["-c", "icns", "-o", outputDirectory.appendingPathComponent("AppIcon.icns").path, iconset.path]
try process.run()
process.waitUntilExit()
try? FileManager.default.removeItem(at: iconset)
exit(process.terminationStatus)
