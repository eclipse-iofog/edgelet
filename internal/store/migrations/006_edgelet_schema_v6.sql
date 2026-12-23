-- Service account of a controller-managed microservice, as last sent by the Controller

ALTER TABLE controller_microservices ADD COLUMN service_account TEXT
