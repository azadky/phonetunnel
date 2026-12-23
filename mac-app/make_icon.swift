import AppKit
import CoreGraphics
import Foundation

let size = CGSize(width: 1024, height: 1024)
let rep = NSBitmapImageRep(
    bitmapDataPlanes: nil,
    pixelsWide: Int(size.width),
    pixelsHigh: Int(size.height),
    bitsPerSample: 8,
    samplesPerPixel: 4,
    hasAlpha: true,
    isPlanar: false,
    colorSpaceName: .deviceRGB,
    bytesPerRow: 0,
    bitsPerPixel: 0
)!

NSGraphicsContext.saveGraphicsState()
let ctx = NSGraphicsContext(bitmapImageRep: rep)!
NSGraphicsContext.current = ctx
let cg = ctx.cgContext

// Rounded macOS icon background
let rect = CGRect(x: 64, y: 64, width: 896, height: 896)
let bgPath = CGPath(roundedRect: rect, cornerWidth: 200, cornerHeight: 200, transform: nil)
cg.saveGState()
cg.addPath(bgPath)
cg.clip()

let colors = [
    NSColor(calibratedRed: 0.05, green: 0.09, blue: 0.14, alpha: 1.0).cgColor,
    NSColor(calibratedRed: 0.07, green: 0.18, blue: 0.22, alpha: 1.0).cgColor,
] as CFArray
let grad = CGGradient(colorsSpace: CGColorSpaceCreateDeviceRGB(), colors: colors, locations: [0.0, 1.0])!
cg.drawLinearGradient(grad, start: CGPoint(x: 64, y: 960), end: CGPoint(x: 960, y: 64), options: [])
cg.restoreGState()

// Subtle border
cg.addPath(bgPath)
cg.setStrokeColor(NSColor(calibratedRed: 0.0, green: 0.83, blue: 0.67, alpha: 0.45).cgColor)
cg.setLineWidth(14)
cg.strokePath()

// Glowing outer tunnel ring
let ringRect = CGRect(x: 200, y: 200, width: 624, height: 624)
cg.setStrokeColor(NSColor(calibratedRed: 0.0, green: 0.83, blue: 0.67, alpha: 0.22).cgColor)
cg.setLineWidth(28)
cg.strokeEllipse(in: ringRect)

// Phone icon on left
let phoneRect = CGRect(x: 230, y: 310, width: 200, height: 390)
let phonePath = CGPath(roundedRect: phoneRect, cornerWidth: 38, cornerHeight: 38, transform: nil)
cg.addPath(phonePath)
cg.setFillColor(NSColor(calibratedRed: 0.0, green: 0.83, blue: 0.67, alpha: 1.0).cgColor)
cg.fillPath()

let screenRect = CGRect(x: 252, y: 356, width: 156, height: 292)
cg.addPath(CGPath(roundedRect: screenRect, cornerWidth: 16, cornerHeight: 16, transform: nil))
cg.setFillColor(NSColor(calibratedRed: 0.06, green: 0.11, blue: 0.16, alpha: 1.0).cgColor)
cg.fillPath()

// Tunnel waves / arrows in middle
cg.setStrokeColor(NSColor(calibratedRed: 0.35, green: 0.96, blue: 0.84, alpha: 1.0).cgColor)
cg.setLineWidth(26)
cg.setLineCap(.round)
cg.setLineJoin(.round)

cg.move(to: CGPoint(x: 465, y: 550))
cg.addLine(to: CGPoint(x: 595, y: 550))
cg.move(to: CGPoint(x: 550, y: 595))
cg.addLine(to: CGPoint(x: 598, y: 550))
cg.addLine(to: CGPoint(x: 550, y: 505))
cg.strokePath()

cg.setStrokeColor(NSColor(calibratedRed: 0.35, green: 0.65, blue: 1.0, alpha: 1.0).cgColor)
cg.move(to: CGPoint(x: 595, y: 455))
cg.addLine(to: CGPoint(x: 465, y: 455))
cg.move(to: CGPoint(x: 510, y: 500))
cg.addLine(to: CGPoint(x: 462, y: 455))
cg.addLine(to: CGPoint(x: 510, y: 410))
cg.strokePath()

// Mac display on right
let macScreen = CGRect(x: 625, y: 380, width: 210, height: 265)
cg.addPath(CGPath(roundedRect: macScreen, cornerWidth: 26, cornerHeight: 26, transform: nil))
cg.setFillColor(NSColor(calibratedRed: 0.35, green: 0.65, blue: 1.0, alpha: 1.0).cgColor)
cg.fillPath()

let macInner = CGRect(x: 646, y: 405, width: 168, height: 215)
cg.addPath(CGPath(roundedRect: macInner, cornerWidth: 12, cornerHeight: 12, transform: nil))
cg.setFillColor(NSColor(calibratedRed: 0.06, green: 0.11, blue: 0.16, alpha: 1.0).cgColor)
cg.fillPath()

// Mac base
let macBase = CGRect(x: 595, y: 342, width: 270, height: 26)
cg.addPath(CGPath(roundedRect: macBase, cornerWidth: 13, cornerHeight: 13, transform: nil))
cg.setFillColor(NSColor(calibratedRed: 0.35, green: 0.65, blue: 1.0, alpha: 1.0).cgColor)
cg.fillPath()

NSGraphicsContext.restoreGraphicsState()

let outPath = CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "/tmp/icon_1024.png"
let pngData = rep.representation(using: .png, properties: [:])!
try pngData.write(to: URL(fileURLWithPath: outPath))
