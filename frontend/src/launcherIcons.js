import {
  Box, Boxes, Container, Package, PackageOpen, Layers, LayoutGrid, PanelsTopLeft, AppWindow, Blocks, Workflow, Cog, Settings, Wrench, Terminal, Code, Braces, CirclePlay,
  HardDrive, HardDriveDownload, HardDriveUpload, Server, ServerCog, Database, DatabaseBackup, Folder, FolderOpen, FolderSync, Files, Archive, Save, Disc3, Usb, Cpu, MemoryStick,
  Network, Router, Wifi, EthernetPort, Globe, Cloud, CloudDownload, CloudUpload, Download, Upload, Link, Shield, ShieldCheck, Lock, KeyRound, Fingerprint, Activity, ChartNoAxesCombined, Gauge,
  Film, Clapperboard, Video, Camera, Image, Images, Tv, Monitor, Projector, Radio, Podcast, Play, Cast, Captions, Webcam, Aperture,
  Music, Music2, Music3, Music4, AudioLines, AudioWaveform, Headphones, Speaker, Volume2, Mic, ListMusic, Album, Guitar, Piano, RadioTower,
  Book, BookOpen, BookOpenText, BookCopy, BookMarked, Bookmark, Library, LibraryBig, Notebook, NotebookPen, FileText, Newspaper, ScrollText, GraduationCap,
  House, HousePlug, Calendar, Clock, Bell, Mail, MessageSquare, ListTodo, ScanLine, Search, RefreshCw,
} from 'lucide-react'

const catalog = {
  Box, Boxes, Container, Package, PackageOpen, Layers, LayoutGrid, PanelsTopLeft, AppWindow, Blocks, Workflow, Cog, Settings, Wrench, Terminal, Code, Braces, CirclePlay,
  HardDrive, HardDriveDownload, HardDriveUpload, Server, ServerCog, Database, DatabaseBackup, Folder, FolderOpen, FolderSync, Files, Archive, Save, Disc3, Usb, Cpu, MemoryStick,
  Network, Router, Wifi, EthernetPort, Globe, Cloud, CloudDownload, CloudUpload, Download, Upload, Link, Shield, ShieldCheck, Lock, KeyRound, Fingerprint, Activity, ChartNoAxesCombined, Gauge,
  Film, Clapperboard, Video, Camera, Image, Images, Tv, Monitor, Projector, Radio, Podcast, Play, Cast, Captions, Webcam, Aperture,
  Music, Music2, Music3, Music4, AudioLines, AudioWaveform, Headphones, Speaker, Volume2, Mic, ListMusic, Album, Guitar, Piano, RadioTower,
  Book, BookOpen, BookOpenText, BookCopy, BookMarked, Bookmark, Library, LibraryBig, Notebook, NotebookPen, FileText, Newspaper, ScrollText, GraduationCap,
  House, HousePlug, Calendar, Clock, Bell, Mail, MessageSquare, ListTodo, ScanLine, Search, RefreshCw,
}
export default new Map(Object.entries(catalog).map(([name, Icon]) => [name.replace(/([a-z0-9])([A-Z])/g, '$1-$2').toLowerCase(), Icon]))
