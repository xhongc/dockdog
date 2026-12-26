require 'date'
require 'json'
require 'uri'
require 'yaml'

root, revision = ARGV
abort 'Usage: ruby scripts/import-appstore.rb UPSTREAM_CHECKOUT COMMIT' unless root && revision&.match?(/\A[0-9a-f]{40}\z/)

def read_yaml(path)
  YAML.safe_load_file(path, permitted_classes: [Date, Time], aliases: true) || {}
end

source = "https://github.com/okxlin/appstore/tree/#{revision}/apps"
catalog = Dir.glob(File.join(root, 'apps', '*')).filter_map do |app|
  id = File.basename(app)
  next unless id.match?(/\A[a-z0-9][a-z0-9_-]{0,62}\z/)

  variants = Dir.glob(File.join(app, '*', 'docker-compose.yml'))
  latest = File.join(app, 'latest', 'docker-compose.yml')
  file = variants.include?(latest) ? latest : variants.max_by { |path|
    File.basename(File.dirname(path)).scan(/\d+|\D+/).map { |part| [part.to_i, part.match?(/\A\d+\z/) ? '' : part] }
  }
  next unless file

  directory = File.dirname(file)
  version = File.basename(directory)
  metadata = read_yaml(File.join(app, 'data.yml'))
  compose = read_yaml(file)
  services = compose.fetch('services', {})
  next unless services.is_a?(Hash) && !services.empty?
  next unless services.values.any? { |service| service.is_a?(Hash) && (service['image'] || service['build']) }

  network = compose.dig('networks', '1panel-network')
  changed = false
  if network == { 'external' => true } || network == { 'external' => true, 'name' => '1panel-network' }
    compose['networks']['1panel-network'] = {}
    changed = true
  end
  services.each_value do |service|
    next unless service.is_a?(Hash) && ['${CONTAINER_NAME}', '$CONTAINER_NAME'].include?(service['container_name'])

    service.delete('container_name')
    changed = true
  end
  yaml = changed ? YAML.dump(compose).delete_prefix("---\n") : File.read(file)

  env_file = %w[.env.sample .env.example].map { |name| File.join(directory, name) }.find { |path| File.file?(path) }
  environment = env_file ? File.read(env_file) : ''
  extras = Dir.children(directory).reject { |name| %w[docker-compose.yml .env.sample .env.example data.yml README.md README-en.md].include?(name) }.sort
  {
    id: id, name: (metadata['name'] || id).to_s,
    description: metadata['description'].to_s, version: version,
    image: services.values.filter_map { |service| service['image'].to_s if service.is_a?(Hash) && service['image'] }.uniq.join(', '),
    compose: yaml, environment: environment, extras: extras,
    source: "#{source}/#{id}/#{URI.encode_www_form_component(version).gsub('+', '%20')}"
  }
rescue Psych::Exception, Errno::ENOENT => e
  warn "#{id}: #{e.message}"
  nil
end

abort 'No Compose templates found' if catalog.empty?
puts JSON.generate(catalog)
